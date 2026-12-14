package job

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/riverqueue/river"
)

type ClosePayWorker struct {
	river.WorkerDefaults[biz.ClosePayArgs]
	gateway biz.PaymentGateway
	repo    biz.PaymentRepo
}

func NewClosePayWorker(gateway biz.PaymentGateway, repo biz.PaymentRepo) *ClosePayWorker {
	return &ClosePayWorker{gateway: gateway, repo: repo}
}

func (w *ClosePayWorker) Work(ctx context.Context, job *river.Job[biz.ClosePayArgs]) error {
	args := job.Args
	if args.PaymentID <= 0 || args.Provider == "" || w.gateway == nil || w.repo == nil {
		return river.JobCancel(fmt.Errorf("close_pay requires payment_id, provider, gateway, and repository"))
	}
	payment, err := w.repo.GetPaymentForJob(ctx, args.PaymentID)
	if err != nil {
		return err
	}
	if payment == nil {
		return fmt.Errorf("payment repository returned an empty payment")
	}
	// A close queued before a provider mismatch must wait for manual retry.
	if args.ReconciliationVersion == 0 && biz.ReconciliationNeedsReview(payment.ReconciliationStatus) {
		return nil
	}
	if !biz.ReconciliationJobCurrent(args.ReconciliationVersion, payment.ReconciliationVersion, payment.ReconciliationStatus) {
		return nil
	}
	method, err := biz.ParsePaymentMethod(payment.Method)
	if err != nil {
		return river.JobCancel(err)
	}
	if method.Provider != args.Provider {
		return river.JobCancel(fmt.Errorf("close_pay provider does not match payment"))
	}
	signed, issued := biz.IssuedLocalPayment(payment)
	waitForSigner := !issued && method.Provider == "alipay" && payment.Status == biz.PaymentStatusClosePending &&
		payment.Action.Type == "" && payment.PrepayLeaseUntil != nil
	var checkedAt time.Time
	if issued || waitForSigner {
		// Sample before querying: absence is evidence only if the query itself
		// started after the signed deadline and safety margin.
		checkedAt, err = w.repo.GetDatabaseTime(ctx)
		if err != nil {
			return err
		}
	}
	if waitForSigner {
		if wait := payment.PrepayLeaseUntil.Sub(checkedAt); wait > 0 {
			return river.JobSnooze(max(time.Second, wait))
		}
	}
	queryRequest := biz.PaymentQueryRequest{Method: method, OutTradeNo: payment.OutTradeNo,
		TransactionID: payment.ThirdPartyTxID, ExpectedProviderAccount: signed.ProviderAccount}
	query, err := w.gateway.Query(ctx, queryRequest)
	applyArgs := biz.CheckPayArgs{PaymentID: payment.ID, Provider: method.Provider, Trigger: "close_pay", ReconciliationVersion: args.ReconciliationVersion}
	if errors.Is(err, biz.ErrProviderOrderNotExist) {
		if issued {
			// An unopened action can still create a trade. Snooze only on
			// absence; existing trades can be settled or closed immediately.
			if wait := signed.ExpiresAt.Add(biz.PaymentExpirySafetyMargin).Sub(checkedAt); wait > 0 {
				return river.JobSnooze(max(time.Second, wait))
			}
			applyArgs.ConfirmSignedAbsentAt = checkedAt
		} else {
			applyArgs.ConfirmUnissued = biz.CanConfirmUnissuedPayment(payment, checkedAt)
		}
		if issued || applyArgs.ConfirmUnissued {
			return w.repo.ApplyPayQuery(ctx, applyArgs, &biz.PaymentQueryResult{
				Method: method, OutTradeNo: payment.OutTradeNo,
				TradeState: biz.TradeStateClosed, Amount: payment.Amount, Currency: payment.Currency,
			})
		}
		return w.repo.MarkReconciliationRequired(ctx, biz.ReconciliationFailure{
			PaymentID: payment.ID, Provider: method.Provider, Attempt: max(1, job.Attempt),
			Reason:    "provider_order_not_exist",
			LastError: "provider absence without proof that previously issued payment parameters are unusable",
		})
	}
	if err != nil {
		return err
	}
	if query == nil {
		return fmt.Errorf("payment provider returned an empty query result")
	}
	if !query.TradeState.IsPending() {
		return w.repo.ApplyPayQuery(ctx, applyArgs, query)
	}
	capabilities, err := w.gateway.Capabilities(method)
	if err != nil {
		return err
	}
	if !capabilities.SupportsClose {
		if args.ReconciliationVersion != 0 {
			// Let the version-fenced exhaustion handler record technical failure.
			return fmt.Errorf("provider does not support payment close")
		}
		return w.repo.MarkReconciliationRequired(ctx, biz.ReconciliationFailure{
			PaymentID: payment.ID, Provider: method.Provider, Attempt: max(1, job.Attempt),
			Reason: "close_failed", LastError: "provider does not support payment close",
		})
	}
	closed, err := biz.CloseProviderTrade(ctx, w.gateway, w.repo, payment, method)
	if errors.Is(err, biz.ErrPaymentReconciliationRequired) {
		return nil // The mismatch has been persisted for manual review.
	}
	if errors.Is(err, biz.ErrProviderTradeStateConflict) {
		// Payment may have won between the initial query and the close request.
		query, queryErr := w.gateway.Query(ctx, queryRequest)
		if queryErr != nil {
			return queryErr
		}
		if query != nil && !query.TradeState.IsPending() {
			return w.repo.ApplyPayQuery(ctx, applyArgs, query)
		}
	}
	if err != nil {
		return err
	}
	if closed == nil {
		return fmt.Errorf("payment provider returned an empty close result")
	}
	if !closed.Success {
		return fmt.Errorf("provider did not confirm payment close")
	}
	return w.repo.ApplyPayQuery(ctx, applyArgs, &biz.PaymentQueryResult{
		Method: method, OutTradeNo: payment.OutTradeNo, TransactionID: closed.TransactionID,
		TradeState: biz.TradeStateClosed, Amount: payment.Amount, Currency: payment.Currency,
	})
}

func (w *ClosePayWorker) NextRetry(job *river.Job[biz.ClosePayArgs]) time.Time {
	return time.Now().Add(time.Second << min(job.Attempt, 6))
}
