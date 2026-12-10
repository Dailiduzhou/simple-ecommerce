package service

import (
	"context"
	"time"

	pb "github.com/Dailiduzhou/simple-ecommerce/api/mall/v1"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type MallService struct {
	pb.UnimplementedMallServer
	productUc  biz.ProductUsecase
	categoryUc biz.CategoryUsecase
	eventUc    biz.EventUsecase
	wellnessUc biz.WellnessUsecase
	log        *log.Helper
}

func NewMallService(productUc biz.ProductUsecase, categoryUc biz.CategoryUsecase, eventUc biz.EventUsecase, wellnessUc biz.WellnessUsecase, logger log.Logger) *MallService {
	return &MallService{productUc: productUc, categoryUc: categoryUc, eventUc: eventUc, wellnessUc: wellnessUc, log: log.NewHelper(logger)}
}

func (s *MallService) CreateProduct(ctx context.Context, req *pb.CreateProductRequest) (*pb.Product, error) {
	actor, err := requireCapability(ctx, biz.CapManageCatalog)
	if err != nil {
		return nil, err
	}
	cover := biz.MediaInfo{MediaID: req.CoverMediaId, OssURL: req.CoverImage}
	p, err := s.productUc.CreateProduct(ctx, actor, req.MerchantId, req.CategoryId, req.Name, req.Price, req.Discount, req.Stock, 1, cover, protoToProductImages(req.MediaAssets), req.Description)
	if err != nil {
		return nil, err
	}
	return toProtoProduct(p)
}

func (s *MallService) GetProduct(ctx context.Context, req *pb.GetProductRequest) (*pb.Product, error) {
	actor, err := authenticatedActor(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.productUc.GetProduct(ctx, actor, req.Id)
	if err != nil {
		return nil, err
	}
	return toProtoProduct(p)
}

func (s *MallService) ListProducts(ctx context.Context, req *pb.ListProductsRequest) (*pb.ListProductsReply, error) {
	pageSize := req.PageSize
	if pageSize == 0 {
		pageSize = 10
	}
	page := req.Page
	if page == 0 {
		page = 1
	}

	ps, total, err := s.productUc.ListProducts(ctx, req.MerchantId, req.CategoryId, managesListedMerchant(ctx, req.MerchantId), pageSize, page)
	if err != nil {
		return nil, err
	}

	var products []*pb.Product
	for i := range ps {
		item, err := toProtoProduct(&ps[i])
		if err != nil {
			return nil, err
		}
		products = append(products, item)
	}

	return &pb.ListProductsReply{
		Products: products,
		Total:    total,
	}, nil
}

// managesListedMerchant reports whether the caller runs a merchant's management
// view and may see that merchant's off-shelf products: an administrator for
// any merchant, a merchant only for their own catalog. Everyone else gets the
// on-shelf listing, whichever filters they send.
func managesListedMerchant(ctx context.Context, merchantID int64) bool {
	claims, ok := biz.ClaimsFromContext(ctx)
	if !ok || claims == nil || merchantID <= 0 {
		return false
	}
	return (biz.Actor{ID: claims.UserID, Role: claims.Role}).CanManageMerchant(merchantID)
}

func (s *MallService) UpdateProduct(ctx context.Context, req *pb.UpdateProductRequest) (*pb.Product, error) {
	actor, err := requireCapability(ctx, biz.CapManageCatalog)
	if err != nil {
		return nil, err
	}
	cover := biz.MediaInfo{MediaID: req.CoverMediaId, OssURL: req.CoverImage}
	p, err := s.productUc.UpdateProduct(ctx, actor, req.Id, req.CategoryId, req.Name, req.Price, req.Discount, cover, protoToProductImages(req.MediaAssets), req.Description)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, pb.ErrorProductNotFound("product %d not found", req.Id)
	}
	return toProtoProduct(p)
}

func (s *MallService) UpdateProductStatus(ctx context.Context, req *pb.UpdateProductStatusRequest) (*pb.UpdateProductStatusReply, error) {
	actor, err := requireCapability(ctx, biz.CapManageCatalog)
	if err != nil {
		return nil, err
	}
	err = s.productUc.UpdateProductStatus(ctx, actor, req.Id, req.Status)
	if err != nil {
		return nil, err
	}
	return &pb.UpdateProductStatusReply{}, nil
}

func (s *MallService) AdjustProductStock(ctx context.Context, req *pb.AdjustProductStockRequest) (*pb.StockAdjustment, error) {
	actor, err := requireCapability(ctx, biz.CapManageCatalog)
	if err != nil {
		return nil, err
	}
	adjustment, err := s.productUc.AdjustStock(ctx, actor, biz.StockAdjustmentInput{ProductID: req.Id, Delta: req.Delta, Reason: req.Reason, IdempotencyKey: req.IdempotencyKey})
	if err != nil {
		return nil, err
	}
	return &pb.StockAdjustment{Id: adjustment.ID, ProductId: adjustment.ProductID, ActorId: adjustment.ActorID,
		Delta: adjustment.Delta, ResultingStock: adjustment.ResultingStock, Reason: adjustment.Reason,
		IdempotencyKey: adjustment.IdempotencyKey, CreatedAt: timestamppb.New(adjustment.CreatedAt)}, nil
}

func (s *MallService) DeleteProduct(ctx context.Context, req *pb.DeleteProductRequest) (*pb.DeleteProductReply, error) {
	actor, err := requireCapability(ctx, biz.CapManageCatalog)
	if err != nil {
		return nil, err
	}
	err = s.productUc.DeleteProduct(ctx, actor, req.Id)
	if err != nil {
		return nil, err
	}
	return &pb.DeleteProductReply{}, nil
}

func (s *MallService) CreateCategory(ctx context.Context, req *pb.CreateCategoryRequest) (*pb.Category, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	c, err := s.categoryUc.CreateCategory(ctx, req.ParentId, req.Name, req.SortOrder)
	if err != nil {
		return nil, err
	}
	return toProtoCategory(c), nil
}

func (s *MallService) ListCategories(ctx context.Context, req *pb.ListCategoriesRequest) (*pb.ListCategoriesReply, error) {
	cs, err := s.categoryUc.ListCategories(ctx, req.ParentId, req.Page, req.PageSize)
	if err != nil {
		return nil, err
	}

	categories := make([]*pb.Category, len(cs))
	for i := range cs {
		categories[i] = toProtoCategory(&cs[i])
	}

	return &pb.ListCategoriesReply{Categories: categories}, nil
}

func (s *MallService) UpdateCategory(ctx context.Context, req *pb.UpdateCategoryRequest) (*pb.Category, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	c, err := s.categoryUc.UpdateCategory(ctx, req.Id, req.Name, req.SortOrder)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, pb.ErrorCategoryNotFound("category %d not found", req.Id)
	}
	return toProtoCategory(c), nil
}

func (s *MallService) DeleteCategory(ctx context.Context, req *pb.DeleteCategoryRequest) (*pb.DeleteCategoryReply, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.categoryUc.DeleteCategory(ctx, req.Id); err != nil {
		return nil, err
	}
	return &pb.DeleteCategoryReply{}, nil
}

func (s *MallService) CreateEvent(ctx context.Context, req *pb.CreateEventRequest) (*pb.Event, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	mediaAssets := protoToMediaInfo(req.MediaAssets)

	e, err := s.eventUc.CreateEvent(
		ctx,
		req.Name,
		0,
		req.CoverImage,
		mediaAssets,
		req.Description,
		timestampToTime(req.StartAt),
		timestampToTime(req.EndAt),
	)
	if err != nil {
		return nil, err
	}
	return toProtoEvent(e), nil
}

func (s *MallService) GetEvent(ctx context.Context, req *pb.GetEventRequest) (*pb.Event, error) {
	e, err := s.eventUc.GetEvent(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, pb.ErrorEventNotFound("event %d not found", req.Id)
	}
	return toProtoEvent(e), nil
}

func (s *MallService) ListEvents(ctx context.Context, req *pb.ListEventsRequest) (*pb.ListEventsReply, error) {
	pageSize := req.PageSize
	if pageSize == 0 {
		pageSize = 10
	}
	page := req.Page
	if page == 0 {
		page = 1
	}

	es, err := s.eventUc.ListEvents(ctx, req.Status, pageSize, page)
	if err != nil {
		return nil, err
	}

	events := make([]*pb.Event, len(es))
	for i := range es {
		events[i] = toProtoEvent(&es[i])
	}

	return &pb.ListEventsReply{Events: events}, nil
}

func (s *MallService) UpdateEvent(ctx context.Context, req *pb.UpdateEventRequest) (*pb.Event, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	mediaAssets := protoToMediaInfo(req.MediaAssets)

	e, err := s.eventUc.UpdateEvent(
		ctx,
		req.Id,
		req.Name,
		req.CoverImage,
		mediaAssets,
		req.Description,
		timestampToTime(req.StartAt),
		timestampToTime(req.EndAt),
	)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, pb.ErrorEventNotFound("event %d not found", req.Id)
	}
	return toProtoEvent(e), nil
}

func (s *MallService) UpdateEventStatus(ctx context.Context, req *pb.UpdateEventStatusRequest) (*pb.UpdateEventStatusReply, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.eventUc.UpdateEventStatus(ctx, req.Id, req.Status); err != nil {
		return nil, err
	}
	return &pb.UpdateEventStatusReply{}, nil
}

func (s *MallService) DeleteEvent(ctx context.Context, req *pb.DeleteEventRequest) (*pb.DeleteEventReply, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.eventUc.DeleteEvent(ctx, req.Id); err != nil {
		return nil, err
	}
	return &pb.DeleteEventReply{}, nil
}

func toProtoProduct(p *biz.Product) (*pb.Product, error) {

	// Compute the charged price with the exact helper the order flow uses so a
	// rendered product can never disagree with what checkout would charge.
	priceMinor, err := biz.ProductPriceMinor(p.Price)
	if err != nil {
		return nil, err
	}
	effectiveMinor, err := biz.EffectivePriceMinor(priceMinor, p.Discount)
	if err != nil {
		return nil, err
	}
	proto := &pb.Product{
		Id:                  p.ID,
		MerchantId:          p.MerchantID,
		CategoryId:          p.CategoryID,
		Name:                p.Name,
		Price:               p.Price.String(),
		Discount:            p.Discount.String(),
		EffectivePriceMinor: effectiveMinor,
		Stock:               p.Stock,
		Status:              int32(p.Status),
		Description:         p.Description,
		CoverImage:          coverImageURL(p.CoverImage),
		MediaAssets:         mediaInfoToProto(p.MediaAssets),
	}
	if len(p.CoverImage) > 0 {
		proto.CoverMediaId = p.CoverImage[0].MediaID
	}
	if !p.CreatedAt.IsZero() {
		proto.CreatedAt = timestamppb.New(p.CreatedAt)
	}
	return proto, nil
}

func toProtoCategory(c *biz.Category) *pb.Category {
	return &pb.Category{
		Id:        c.ID,
		ParentId:  c.ParentID,
		Name:      c.Name,
		SortOrder: c.SortOrder,
	}
}

func toProtoEvent(e *biz.Event) *pb.Event {
	proto := &pb.Event{
		Id:          e.ID,
		Name:        e.Name,
		Status:      int32(e.Status),
		CoverImage:  coverImageURL(e.CoverImage),
		MediaAssets: mediaInfoToProto(e.MediaAssets),
		Description: e.Description,
	}
	if !e.StartAt.IsZero() {
		proto.StartAt = timestamppb.New(e.StartAt)
	}
	if !e.EndAt.IsZero() {
		proto.EndAt = timestamppb.New(e.EndAt)
	}
	if !e.CreatedAt.IsZero() {
		proto.CreatedAt = timestamppb.New(e.CreatedAt)
	}
	return proto
}

func mediaInfoToProto(infos []biz.MediaInfo) []*pb.MediaInfo {
	result := make([]*pb.MediaInfo, len(infos))
	for i, info := range infos {
		result[i] = &pb.MediaInfo{
			OssUrl:      info.OssURL,
			BucketName:  info.BucketName,
			ObjectKey:   info.ObjectKey,
			ContentType: info.ContentType,
			Size:        info.Size,
			MediaId:     info.MediaID,
		}
	}
	return result
}

func protoToProductImages(infos []*pb.MediaInfo) []biz.MediaInfo {
	result := protoToMediaInfo(infos)
	for i, info := range infos {
		result[i].MediaID = info.GetMediaId()
	}
	return result
}

func protoToMediaInfo(infos []*pb.MediaInfo) []biz.MediaInfo {
	if len(infos) == 0 {
		return nil
	}
	result := make([]biz.MediaInfo, len(infos))
	for i, info := range infos {
		if info == nil {
			continue
		}
		result[i] = biz.MediaInfo{
			OssURL:      info.OssUrl,
			BucketName:  info.BucketName,
			ObjectKey:   info.ObjectKey,
			ContentType: info.ContentType,
			Size:        info.Size,
		}
	}
	return result
}

func timestampToTime(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}

func coverImageURL(infos []biz.MediaInfo) string {
	if len(infos) == 0 {
		return ""
	}
	return infos[0].OssURL
}
