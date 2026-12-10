package service

import (
	"context"
	"errors"
	"testing"
	"time"

	pb "github.com/Dailiduzhou/simple-ecommerce/api/user/v1"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/Dailiduzhou/simple-ecommerce/pkg/pwdhash"
	kratoserrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/durationpb"
)

type fakeUserRepo struct {
	createUser         func(ctx context.Context, nickname, phoneHash, phoneEncrypt, passwordHash string) (*biz.User, error)
	getUserByID        func(ctx context.Context, id int64) (*biz.User, error)
	getUserByPhoneHash func(ctx context.Context, phoneHash string) (*biz.User, error)
	updateUser         func(ctx context.Context, id int64, nickname, realName string) (*biz.User, error)
	updateUserPassword func(ctx context.Context, id int64, passwordHash string) error
	updateUserRole     func(ctx context.Context, id int64, role biz.Role) error
	deleteUser         func(ctx context.Context, id int64) error
}

func (r *fakeUserRepo) CreateUser(ctx context.Context, nickname, phoneHash, phoneEncrypt, passwordHash string) (*biz.User, error) {
	return r.createUser(ctx, nickname, phoneHash, phoneEncrypt, passwordHash)
}

func (r *fakeUserRepo) GetUserByID(ctx context.Context, id int64) (*biz.UserProfile, error) {
	u, err := r.getUserByID(ctx, id)
	return u.Profile(), err
}

func (r *fakeUserRepo) GetUserByPhoneHash(ctx context.Context, phoneHash string) (*biz.User, error) {
	u, err := r.getUserByPhoneHash(ctx, phoneHash)
	if u != nil && u.AuthVersion == 0 {
		copy := *u
		copy.AuthVersion = 1
		return &copy, err
	}
	return u, err
}

func (r *fakeUserRepo) UpdateUser(ctx context.Context, id int64, nickname, realName string) (*biz.UserProfile, error) {
	u, err := r.updateUser(ctx, id, nickname, realName)
	return u.Profile(), err
}

func (r *fakeUserRepo) UpdateUserPassword(ctx context.Context, id, expectedVersion int64, passwordHash string) error {
	if r.updateUserPassword == nil {
		return nil
	}
	return r.updateUserPassword(ctx, id, passwordHash)
}

func (r *fakeUserRepo) UpdateUserRole(ctx context.Context, id int64, role biz.Role) error {
	if r.updateUserRole == nil {
		return nil
	}
	return r.updateUserRole(ctx, id, role)
}

func (r *fakeUserRepo) CountAdmins(context.Context) (int64, error) { return 1, nil }

func (r *fakeUserRepo) DeleteUser(ctx context.Context, id int64) error {
	return r.deleteUser(ctx, id)
}

type fakeAuthRepo struct{ reviewAuthStore }

func testAuthConf() *conf.Auth {
	return &conf.Auth{
		AccessTokenSecret:   "access-secret",
		AccessTokenTimeout:  durationpb.New(time.Hour),
		RefreshTokenSecret:  "refresh-secret",
		RefreshTokenTimeout: durationpb.New(24 * time.Hour),
		PhoneSecret:         "phone-secret",
	}
}

func newTestUserService(userRepo biz.UserRepo) *UserService {
	ac := testAuthConf()
	authUc := biz.NewAuthUsecase(userRepo, &fakeAuthRepo{}, ac)
	userUc := biz.NewUserUsecase(userRepo, &fakeAuthRepo{}, ac, log.DefaultLogger)
	return NewUserService(authUc, userUc, nil, nil, log.DefaultLogger)
}

func TestUserService_Register(t *testing.T) {
	repo := &fakeUserRepo{
		getUserByPhoneHash: func(ctx context.Context, phoneHash string) (*biz.User, error) {
			return nil, nil
		},
		createUser: func(ctx context.Context, nickname, phoneHash, phoneEncrypt, passwordHash string) (*biz.User, error) {
			return &biz.User{ID: 7, Nickname: nickname, PhoneHash: phoneHash, PhoneEncrypt: phoneEncrypt, PasswordHash: passwordHash, Role: "user"}, nil
		},
	}
	s := newTestUserService(repo)

	got, err := s.Register(context.Background(), &pb.RegisterRequest{
		Phone:    "13800138000",
		Password: "secret-pass",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(7), got.Id)
}

func TestUserService_Login(t *testing.T) {
	passwordHash, err := pwdhash.HashPassword("secret-pass")
	require.NoError(t, err)
	repo := &fakeUserRepo{
		getUserByPhoneHash: func(ctx context.Context, phoneHash string) (*biz.User, error) {
			return &biz.User{ID: 9, PasswordHash: passwordHash, Role: "admin"}, nil
		},
	}
	s := newTestUserService(repo)

	got, err := s.Login(context.Background(), &pb.LoginRequest{
		Phone:    "13800138000",
		Password: "secret-pass",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(9), got.Id)
	assert.NotEmpty(t, got.Token)
	assert.NotEmpty(t, got.RefreshToken)

	claims, err := s.authUc.ParseAccessToken(got.Token)
	require.NoError(t, err)
	assert.Equal(t, int64(9), claims.UserID)
	assert.Equal(t, biz.RoleAdmin, claims.Role)
}

func TestUserService_GetUser_NotFound(t *testing.T) {
	repo := &fakeUserRepo{
		getUserByID: func(ctx context.Context, id int64) (*biz.User, error) {
			assert.Equal(t, int64(404), id)
			return nil, nil
		},
	}
	s := newTestUserService(repo)

	got, err := s.GetUser(authenticatedPaymentContext(404, "user"), &pb.GetUserRequest{Id: 404})
	require.Error(t, err)
	assert.Nil(t, got)
	assert.True(t, pb.IsUserNotFound(err))
}

func TestUserService_UpdateUser(t *testing.T) {
	repo := &fakeUserRepo{
		updateUser: func(ctx context.Context, id int64, nickname, realName string) (*biz.User, error) {
			assert.Equal(t, int64(3), id)
			assert.Equal(t, "nick", nickname)
			assert.Equal(t, "real", realName)
			return &biz.User{ID: id, Nickname: nickname, RealName: realName, Role: "user"}, nil
		},
	}
	s := newTestUserService(repo)

	got, err := s.UpdateUser(authenticatedPaymentContext(3, "user"), &pb.UpdateUserRequest{
		Id:       3,
		Nickname: "nick",
		RealName: "real",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(3), got.Id)
	assert.Equal(t, "nick", got.Nickname)
	assert.Equal(t, "real", got.RealName)
	assert.Equal(t, "user", got.Role)
}

func TestUserService_RejectsCrossUserAccess(t *testing.T) {
	s := newTestUserService(&fakeUserRepo{})
	_, err := s.GetUser(authenticatedPaymentContext(3, "user"), &pb.GetUserRequest{Id: 4})
	require.True(t, kratoserrors.IsForbidden(err))
}

// A negative path id is a client error. It used to resolve to the caller, so
// an administrator sending DELETE /v1/users/-1 deleted their own account.
func TestUserService_NegativeIdIsRejectedNotResolvedToTheCaller(t *testing.T) {
	calls := 0
	repo := &fakeUserRepo{
		getUserByID: func(context.Context, int64) (*biz.User, error) { calls++; return nil, nil },
		updateUser:  func(context.Context, int64, string, string) (*biz.User, error) { calls++; return nil, nil },
		deleteUser:  func(context.Context, int64) error { calls++; return nil },
	}
	s := newTestUserService(repo)
	for name, call := range map[string]func() error{
		"get": func() error {
			_, err := s.GetUser(authenticatedPaymentContext(1, "admin"), &pb.GetUserRequest{Id: -1})
			return err
		},
		"update": func() error {
			_, err := s.UpdateUser(authenticatedPaymentContext(1, "admin"), &pb.UpdateUserRequest{Id: -1, Nickname: "x"})
			return err
		},
		"delete": func() error {
			_, err := s.DeleteUser(authenticatedPaymentContext(1, "admin"), &pb.DeleteUserRequest{Id: -1})
			return err
		},
	} {
		err := call()
		require.Equal(t, int32(400), kratoserrors.FromError(err).Code, name)
	}
	require.Zero(t, calls, "a negative id must never reach the repository")

	// Zero stays the conventional "me" and resolves to the authenticated id.
	repo.getUserByID = func(_ context.Context, id int64) (*biz.User, error) {
		require.Equal(t, int64(3), id)
		return &biz.User{ID: 3}, nil
	}
	got, err := s.GetUser(authenticatedPaymentContext(3, "user"), &pb.GetUserRequest{})
	require.NoError(t, err)
	require.Equal(t, int64(3), got.Id)
}

func TestUserService_ChangePasswordUsesTheAuthenticatedAccount(t *testing.T) {
	oldHash, err := pwdhash.HashPassword("secret-pass")
	require.NoError(t, err)
	var rotated int64
	repo := &fakeUserRepo{
		getUserByID: func(_ context.Context, id int64) (*biz.User, error) {
			return &biz.User{ID: id, PasswordHash: oldHash}, nil
		},
		updateUserPassword: func(_ context.Context, id int64, _ string) error {
			rotated = id
			return nil
		},
	}
	s := newTestUserService(repo)

	// The handler takes the account from the verified claims, never the body.
	_, err = s.ChangePassword(authenticatedPaymentContext(9, "user"), &pb.ChangePasswordRequest{OldPassword: "secret-pass", NewPassword: "brand-new-pass"})
	require.NoError(t, err)
	require.Equal(t, int64(9), rotated)
}

func TestUserService_ChangePasswordRequiresAuthentication(t *testing.T) {
	s := newTestUserService(&fakeUserRepo{})
	_, err := s.ChangePassword(context.Background(), &pb.ChangePasswordRequest{OldPassword: "secret-pass", NewPassword: "brand-new-pass"})
	require.Error(t, err)
	require.True(t, kratoserrors.IsUnauthorized(err))
}

func TestUserService_DeleteUser(t *testing.T) {
	repo := &fakeUserRepo{
		deleteUser: func(ctx context.Context, id int64) error {
			assert.Equal(t, int64(5), id)
			return nil
		},
	}
	s := newTestUserService(repo)

	got, err := s.DeleteUser(authenticatedPaymentContext(5, "user"), &pb.DeleteUserRequest{Id: 5})
	require.NoError(t, err)
	assert.NotNil(t, got)
}

func TestUserService_DeleteUser_Error(t *testing.T) {
	repo := &fakeUserRepo{
		deleteUser: func(ctx context.Context, id int64) error {
			return errors.New("db failed")
		},
	}
	s := newTestUserService(repo)

	got, err := s.DeleteUser(authenticatedPaymentContext(5, "user"), &pb.DeleteUserRequest{Id: 5})
	require.Error(t, err)
	assert.Nil(t, got)
	assert.Equal(t, int32(500), kratoserrors.FromError(err).Code)
}

func (r *fakeUserRepo) GetAuthUser(ctx context.Context, id int64) (*biz.User, error) {
	u, err := r.getUserByID(ctx, id)
	if u != nil && u.AuthVersion == 0 {
		copy := *u
		copy.AuthVersion = 1
		return &copy, err
	}
	return u, err
}

func TestUserService_Logout(t *testing.T) {
	passwordHash, err := pwdhash.HashPassword("secret-pass")
	require.NoError(t, err)
	repo := &fakeUserRepo{
		getUserByID: func(context.Context, int64) (*biz.User, error) {
			return &biz.User{ID: 9, Role: "user", AuthVersion: 1}, nil
		},
		getUserByPhoneHash: func(ctx context.Context, phoneHash string) (*biz.User, error) {
			return &biz.User{ID: 9, PasswordHash: passwordHash, Role: "user"}, nil
		},
	}
	store := &fakeAuthRepo{}
	ac := testAuthConf()
	authUc := biz.NewAuthUsecase(repo, store, ac)
	userUc := biz.NewUserUsecase(repo, store, ac, log.DefaultLogger)
	s := NewUserService(authUc, userUc, nil, nil, log.DefaultLogger)
	ctx := context.Background()

	login, err := s.Login(ctx, &pb.LoginRequest{Phone: "13800138000", Password: "secret-pass"})
	require.NoError(t, err)
	claims, err := authUc.ParseAccessToken(login.Token)
	require.NoError(t, err)

	// Logout revokes the access token and burns the supplied refresh token.
	_, err = s.Logout(biz.WithClaims(ctx, claims), &pb.LogoutRequest{RefreshToken: login.RefreshToken})
	require.NoError(t, err)
	require.Error(t, authUc.ValidateSession(ctx, claims), "logout must revoke the entire session")
	_, err = s.RefreshToken(ctx, &pb.RefreshRequest{RefreshToken: login.RefreshToken})
	require.Error(t, err, "logout must burn the refresh token")

	// Unauthenticated logout is rejected before any revocation happens.
	_, err = s.Logout(ctx, &pb.LogoutRequest{})
	require.True(t, kratoserrors.IsUnauthorized(err))

	// A garbage refresh token is ignored: the access token is still revoked.
	second, err := authUc.StartSession(ctx, &biz.User{ID: 9, Role: "user", AuthVersion: 1})
	require.NoError(t, err)
	secondClaims, err := authUc.ParseAccessToken(second.AccessToken)
	require.NoError(t, err)
	_, err = s.Logout(biz.WithClaims(ctx, secondClaims), &pb.LogoutRequest{RefreshToken: "garbage-token"})
	require.NoError(t, err)
	require.Error(t, authUc.ValidateSession(ctx, secondClaims))
}

func (r *fakeAuthRepo) ReserveLoginAttempt(context.Context, string, int64, time.Duration) (time.Duration, error) {
	return 0, nil
}
