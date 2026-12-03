package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/go-sql-driver/mysql"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	api "github.com/jmbenlloch/next_duck/rpc/api/apiconnect"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestPasswordLength(t *testing.T) {
	for _, invalid := range []string{"", "12345", strings.Repeat("🔑", 5), strings.Repeat("a", 64), strings.Repeat("🔑", 64)} {
		_, err := passwordHash(invalid)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	}
	for _, valid := range []string{"123456", strings.Repeat("a", 63), strings.Repeat("🔑", 63)} {
		hash, err := passwordHash(valid)
		require.NoError(t, err)
		require.True(t, passwordMatches(hash, valid))
		changed := []rune(valid)
		changed[len(changed)-1] = 'x'
		require.False(t, passwordMatches(hash, string(changed)))
	}
}

func TestExistingPasswordStillWorks(t *testing.T) {
	password := strings.Repeat("a", 72)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	require.True(t, passwordMatches(hash, password))
	require.False(t, passwordMatches(hash, password+"b"))
}

func TestEveryDUCKProcedureHasAnExplicitRole(t *testing.T) {
	for _, file := range []protoreflect.FileDescriptor{pb.File_api_proto, pb.File_lifecycle_proto, pb.File_auth_proto} {
		services := file.Services()
		for i := 0; i < services.Len(); i++ {
			s := services.Get(i)
			methods := s.Methods()
			for j := 0; j < methods.Len(); j++ {
				path := "/" + string(s.FullName()) + "/" + string(methods.Get(j).Name())
				_, ok := rolesByProcedure[path]
				require.True(t, ok, path)
			}
		}
	}
}
func TestAuthDiscoveryAndDisabledAdministration(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		a := newAuthServer(nil, enabled)
		mux := http.NewServeMux()
		mux.Handle(api.NewAuthHandler(a, connect.WithInterceptors(a.interceptor())))
		s := httptest.NewServer(mux)
		client := api.NewAuthClient(s.Client(), s.URL)
		ctx := context.Background()
		res, err := client.GetAuthStatus(ctx, connect.NewRequest(&emptypb.Empty{}))
		require.NoError(t, err)
		require.Equal(t, enabled, res.Msg.Enabled)
		_, err = client.ListUsers(ctx, connect.NewRequest(&emptypb.Empty{}))
		if enabled {
			require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
		} else {
			require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
		}
		s.Close()
	}
}

// Run against an empty, migrated, disposable MySQL database named duck_auth_test.
func TestAuthMySQL(t *testing.T) {
	dsn := os.Getenv("DUCK_AUTH_TEST_DSN")
	if dsn == "" {
		t.Skip("set DUCK_AUTH_TEST_DSN for the MySQL session and permission tests")
	}
	cfg, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	require.Equal(t, "duck_auth_test", cfg.DBName)
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer db.Close()
	ctx := context.Background()
	a := newAuthServer(db, true)
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM authUsers").Scan(&count))
	require.Zero(t, count, "fixture must start empty")
	defer db.Exec("DELETE FROM authUsers WHERE username IN ('test-admin','test-reader','test-fpga')")
	require.NoError(t, a.bootstrap(ctx, "test-admin", "test-admin-password"))
	require.Error(t, a.bootstrap(ctx, "other-admin", "test-admin-password"))
	require.NoError(t, a.checkInstallation(ctx))
	mux := http.NewServeMux()
	opts := connect.WithInterceptors(a.interceptor())
	mux.Handle(api.NewAuthHandler(a, opts))
	// Stub mutation handlers: permissions are checked before reaching the handler.
	mux.Handle(api.NewDuckAPIHandler(api.UnimplementedDuckAPIHandler{}, opts))
	mux.Handle(api.NewRunLifecycleV2Handler(api.UnimplementedRunLifecycleV2Handler{}, opts))
	s := httptest.NewServer(mux)
	defer s.Close()
	authClient := api.NewAuthClient(s.Client(), s.URL)
	duck := api.NewDuckAPIClient(s.Client(), s.URL)
	lifecycle := api.NewRunLifecycleV2Client(s.Client(), s.URL)
	login := func(name, password string) *pb.BrowserSession {
		r, e := authClient.Login(ctx, connect.NewRequest(&pb.LoginRequest{Username: name, Password: password}))
		require.NoError(t, e)
		return r.Msg
	}
	admin := login("test-admin", "test-admin-password")
	save := func(u *pb.Account, create bool, password string) {
		r := connect.NewRequest(&pb.SaveUserRequest{User: u, Password: password, Create: create})
		r.Header().Set("Authorization", "Bearer "+admin.AccessToken)
		saved, err := authClient.SaveUser(ctx, r)
		require.NoError(t, err)
		require.NotEmpty(t, saved.Msg.Revision)
		u.Revision = saved.Msg.Revision
	}
	reader := &pb.Account{Username: "test-reader"}
	save(reader, true, "test-reader-password")
	session := login(reader.Username, "test-reader-password")
	identity := func(token string) error {
		r := connect.NewRequest(&emptypb.Empty{})
		r.Header().Set("Authorization", "Bearer "+token)
		_, e := authClient.GetIdentity(ctx, r)
		return e
	}
	require.NoError(t, identity(session.AccessToken))
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(identity(session.RefreshToken)))
	start := func(token string) connect.Code {
		r := connect.NewRequest(&pb.PrepareRequest{})
		r.Header().Set("Authorization", "Bearer "+token)
		_, e := lifecycle.PrepareRun(ctx, r)
		return connect.CodeOf(e)
	}
	configure := func(token string) connect.Code {
		r := connect.NewRequest(&pb.UpdateGDCRequest{})
		r.Header().Set("Authorization", "Bearer "+token)
		_, e := duck.UpdateGDC(ctx, r)
		return connect.CodeOf(e)
	}
	require.Equal(t, connect.CodePermissionDenied, start(session.AccessToken))
	require.Equal(t, connect.CodePermissionDenied, configure(session.AccessToken))
	reader.Roles = []string{"configuration"}
	save(reader, false, "")
	require.Equal(t, connect.CodeUnimplemented, configure(session.AccessToken))
	require.Equal(t, connect.CodePermissionDenied, start(session.AccessToken))
	require.Equal(t, connect.CodeUnauthenticated, start(""))
	// Two open forms observe the same version. A later password reset or delete
	// from the stale form must not undo the committed role removal.
	listUsers := connect.NewRequest(&emptypb.Empty{})
	listUsers.Header().Set("Authorization", "Bearer "+admin.AccessToken)
	users, err := authClient.ListUsers(ctx, listUsers)
	require.NoError(t, err)
	var adminRevision string
	for _, user := range users.Msg.Users {
		if user.Username == admin.User.Username {
			adminRevision = user.Revision
		}
		if user.Username == reader.Username {
			require.Equal(t, reader.Revision, user.Revision)
		}
	}
	stale := &pb.Account{Username: reader.Username, Roles: reader.Roles, Revision: reader.Revision}
	reader.Roles = nil
	save(reader, false, "")
	for _, version := range []string{stale.Revision, ""} {
		stale.Revision = version
		edit := connect.NewRequest(&pb.SaveUserRequest{User: stale, Password: "stale-reader-password"})
		edit.Header().Set("Authorization", "Bearer "+admin.AccessToken)
		_, err = authClient.SaveUser(ctx, edit)
		require.Equal(t, connect.CodeAborted, connect.CodeOf(err))
		remove := connect.NewRequest(&pb.UserKey{Username: reader.Username, Revision: version})
		remove.Header().Set("Authorization", "Bearer "+admin.AccessToken)
		_, err = authClient.DeleteUser(ctx, remove)
		require.Equal(t, connect.CodeAborted, connect.CodeOf(err))
	}
	require.Equal(t, connect.CodePermissionDenied, configure(session.AccessToken))
	// Access expiry and one-time refresh rotation are independent.
	_, err = db.Exec("UPDATE authSessions SET access_until=0 WHERE username=?", reader.Username)
	require.NoError(t, err)
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(identity(session.AccessToken)))
	refresh := connect.NewRequest(&pb.RefreshRequest{RefreshToken: session.RefreshToken})
	rotated, err := authClient.Refresh(ctx, refresh)
	require.NoError(t, err)
	require.NotEqual(t, session.RefreshToken, rotated.Msg.RefreshToken)
	_, err = authClient.Refresh(ctx, refresh)
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	require.NoError(t, identity(rotated.Msg.AccessToken))
	_, err = authClient.Logout(ctx, connect.NewRequest(&pb.RefreshRequest{RefreshToken: rotated.Msg.RefreshToken}))
	require.NoError(t, err)
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(identity(rotated.Msg.AccessToken)))
	svc := &pb.Account{Username: "test-fpga", Roles: []string{"run_control"}, ServiceAccount: true}
	save(svc, true, "")
	issue := connect.NewRequest(&pb.CreateTokenRequest{Username: svc.Username, Label: "controller", ValidDays: 36525})
	issue.Header().Set("Authorization", "Bearer "+admin.AccessToken)
	service, err := authClient.CreateServiceToken(ctx, issue)
	require.NoError(t, err)
	require.Equal(t, connect.CodeUnimplemented, start(service.Msg.Token))
	require.Equal(t, connect.CodePermissionDenied, configure(service.Msg.Token))
	list := connect.NewRequest(&emptypb.Empty{})
	list.Header().Set("Authorization", "Bearer "+service.Msg.Token)
	_, err = authClient.ListUsers(ctx, list)
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
	list.Header().Set("Authorization", "Bearer "+admin.AccessToken)
	tokens, err := authClient.ListServiceTokens(ctx, list)
	require.NoError(t, err)
	require.Len(t, tokens.Msg.Tokens, 1)
	require.False(t, strings.Contains(tokens.Msg.String(), service.Msg.Token))
	revoke := connect.NewRequest(&pb.TokenKey{Id: tokens.Msg.Tokens[0].Id})
	revoke.Header().Set("Authorization", "Bearer "+admin.AccessToken)
	_, err = authClient.RevokeServiceToken(ctx, revoke)
	require.NoError(t, err)
	require.Equal(t, connect.CodeUnauthenticated, start(service.Msg.Token))
	next, err := authClient.CreateServiceToken(ctx, issue)
	require.NoError(t, err)
	svc.Disabled = true
	save(svc, false, "")
	svc.Disabled = false
	save(svc, false, "")
	require.Equal(t, connect.CodeUnauthenticated, start(next.Msg.Token))
	// Resetting a password invalidates both halves of an existing session.
	userSession := login(reader.Username, "test-reader-password")
	save(reader, false, "new-reader-password")
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(identity(userSession.AccessToken)))
	_, err = authClient.Refresh(ctx, connect.NewRequest(&pb.RefreshRequest{RefreshToken: userSession.RefreshToken}))
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
	remove := connect.NewRequest(&pb.UserKey{Username: "test-admin", Revision: adminRevision})
	remove.Header().Set("Authorization", "Bearer "+admin.AccessToken)
	_, err = authClient.DeleteUser(ctx, remove)
	require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}
