package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	readRole = 1 << iota
	runRole
	configRole
	adminRole
)
const accessLifetime = 15 * time.Minute
const refreshLifetime = 7 * 24 * time.Hour
const authPrefix = "/apiService.Auth/"

type authServer struct {
	db         *sql.DB
	enabled    bool
	loginSlots chan struct{}
}
type identityKey struct{}

func newAuthServer(db *sql.DB, enabled bool) *authServer {
	return &authServer{db: db, enabled: enabled, loginSlots: make(chan struct{}, 8)}
}
func authError(code connect.Code, message string) error {
	return connect.NewError(code, errors.New(message))
}
func invalidCredentials() error {
	return authError(connect.CodeUnauthenticated, "Invalid or expired credentials")
}

var rolesByProcedure = func() map[string]int {
	rules := map[string]int{}
	add := func(service string, role int, methods string) {
		for _, name := range strings.Fields(methods) {
			rules["/apiService."+service+"/"+name] = role
		}
	}
	add("DuckAPI", readRole, "GetProcessStates GetGDCs GetGDC GetLDCs GetLDC GetEquipments GetEquipment GetRateHistory GetRunNumber CheckDisabled GetToken GetTestDevicesStates ListTestDevices GetTestDeviceStatistics")
	add("DuckAPI", runRole, "RestartServices StartTestDevices StopTestDevices")
	add("DuckAPI", configRole, "CreateGDC UpdateGDC DeleteGDC CreateLDC UpdateLDC DeleteLDC CreateEquipment UpdateEquipment DeleteEquipment GetDecoderConfiguration UpdateDecoderConfiguration GetTopiConfiguration UpdateTopiConfiguration ListTopiConfigurations")
	add("RunLifecycleV2", readRole, "GetRunControlState GetOperation GetRunInstance GetRunRoutingHistory")
	add("RunLifecycleV2", runRole, "PrepareRun ClaimAcquisition StopRunInstance AbortPreparation")
	add("Auth", 0, "GetAuthStatus Login Refresh Logout")
	add("Auth", readRole, "GetIdentity")
	add("Auth", adminRole, "ListUsers SaveUser DeleteUser ListServiceTokens CreateServiceToken RevokeServiceToken")
	return rules
}()

func (a *authServer) interceptor() connect.Interceptor {
	return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			procedure := req.Spec().Procedure
			if !a.enabled {
				if strings.HasPrefix(procedure, authPrefix) && procedure != authPrefix+"GetAuthStatus" {
					return nil, authError(connect.CodeFailedPrecondition, "Authentication is disabled")
				}
				return next(ctx, req)
			}
			required, ok := rolesByProcedure[procedure]
			if !ok {
				return nil, authError(connect.CodePermissionDenied, "Procedure has no assigned role")
			}
			if required != 0 {
				user, err := a.authorize(ctx, req.Header().Get("Authorization"), required)
				if err != nil {
					return nil, err
				}
				ctx = context.WithValue(ctx, identityKey{}, user)
			}
			resp, err := next(ctx, req)
			if strings.HasPrefix(procedure, authPrefix) {
				if err != nil && connect.CodeOf(err) == connect.CodeUnknown {
					return nil, authError(connect.CodeInternal, "Authentication database operation failed")
				}
				if err == nil {
					resp.Header().Set("Cache-Control", "no-store")
				}
			}
			return resp, err
		}
	})
}
func (a *authServer) metrics(next http.Handler) http.Handler {
	if !a.enabled {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.authorize(r.Context(), r.Header.Get("Authorization"), readRole); err != nil {
			status := http.StatusUnauthorized
			if connect.CodeOf(err) == connect.CodeUnavailable {
				status = http.StatusServiceUnavailable
			}
			http.Error(w, http.StatusText(status), status)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var roleNames = []struct {
	name string
	bit  int
}{{"read", readRole}, {"run_control", runRole}, {"configuration", configRole}, {"user_admin", adminRole}}

func account(name string, mask int, disabled, service bool) *pb.Account {
	u := &pb.Account{Username: name, Disabled: disabled, ServiceAccount: service}
	for _, role := range roleNames {
		if mask&role.bit != 0 {
			u.Roles = append(u.Roles, role.name)
		}
	}
	return u
}
func roleMask(names []string) (int, error) {
	mask := readRole
	for _, name := range names {
		found := false
		for _, role := range roleNames {
			if role.name == name {
				mask |= role.bit
				found = true
				break
			}
		}
		if !found {
			return 0, authError(connect.CodeInvalidArgument, "Unknown account role")
		}
	}
	return mask, nil
}
func digest(token string) []byte { sum := sha256.Sum256([]byte(token)); return sum[:] }
func secret(prefix string) string {
	var raw [32]byte
	rand.Read(raw[:])
	return prefix + base64.RawURLEncoding.EncodeToString(raw[:])
}
func (a *authServer) authorize(ctx context.Context, header string, role int) (*pb.Account, error) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || len(token) != 47 {
		return nil, invalidCredentials()
	}
	var query string
	switch token[:4] {
	case "dka_":
		query = "SELECT u.username,u.roles,u.service_account FROM authSessions s JOIN authUsers u USING(username) WHERE s.access_hash=? AND s.access_until>? AND u.disabled=0"
	case "dks_":
		query = "SELECT u.username,u.roles,u.service_account FROM authServiceTokens s JOIN authUsers u USING(username) WHERE s.token_hash=? AND s.expires_at>? AND u.disabled=0 AND u.service_account=1"
	default:
		return nil, invalidCredentials()
	}
	var name string
	var mask int
	var service bool
	err := a.db.QueryRowContext(ctx, query, digest(token), time.Now().Unix()).Scan(&name, &mask, &service)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalidCredentials()
	}
	if err != nil {
		return nil, authError(connect.CodeUnavailable, "Authentication database unavailable")
	}
	if mask&role == 0 {
		return nil, authError(connect.CodePermissionDenied, "Account lacks the required role")
	}
	return account(name, mask, false, service), nil
}

func (a *authServer) GetAuthStatus(context.Context, *connect.Request[emptypb.Empty]) (*connect.Response[pb.AuthStatus], error) {
	return connect.NewResponse(&pb.AuthStatus{Enabled: a.enabled}), nil
}
func (a *authServer) GetIdentity(ctx context.Context, _ *connect.Request[emptypb.Empty]) (*connect.Response[pb.Account], error) {
	return connect.NewResponse(ctx.Value(identityKey{}).(*pb.Account)), nil
}

// A missing or service-only username takes the same password verification path.
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("no interactive account"), bcrypt.DefaultCost)

func (a *authServer) Login(ctx context.Context, req *connect.Request[pb.LoginRequest]) (*connect.Response[pb.BrowserSession], error) {
	select {
	case a.loginSlots <- struct{}{}:
		defer func() { <-a.loginSlots }()
	default:
		return nil, authError(connect.CodeResourceExhausted, "Login is busy. Try again shortly")
	}
	in := req.Msg
	if !usernamePattern.MatchString(in.Username) || len(in.Password) > maxPasswordBytes {
		return nil, invalidCredentials()
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var hash []byte
	var mask int
	var disabled, service bool
	var retryAt int64
	err = tx.QueryRowContext(ctx, "SELECT password_hash,roles,disabled,service_account,login_after FROM authUsers WHERE username=? FOR UPDATE", in.Username).Scan(&hash, &mask, &disabled, &service, &retryAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	now := time.Now().Unix()
	if retryAt > now {
		return nil, invalidCredentials()
	}
	hasPassword := len(hash) > 0
	if !hasPassword {
		hash = dummyPasswordHash
	}
	if !passwordMatches(hash, in.Password) || !hasPassword || disabled || service || err != nil {
		if err == nil && !service && !disabled {
			if _, err = tx.ExecContext(ctx, "UPDATE authUsers SET login_after=IF(failed_attempts>=4,?,0),failed_attempts=LEAST(failed_attempts+1,5) WHERE username=?", now+60, in.Username); err != nil {
				return nil, err
			}
			if err = tx.Commit(); err != nil {
				return nil, err
			}
		}
		return nil, invalidCredentials()
	}
	if _, err = tx.ExecContext(ctx, "UPDATE authUsers SET failed_attempts=0,login_after=0 WHERE username=?", in.Username); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM authSessions WHERE refresh_until<=? LIMIT 100", now); err != nil {
		return nil, err
	}
	session := newSession(account(in.Username, mask, false, false))
	_, err = tx.ExecContext(ctx, "INSERT INTO authSessions(access_hash,refresh_hash,username,access_until,refresh_until) VALUES(?,?,?,?,?)", digest(session.AccessToken), digest(session.RefreshToken), in.Username, now+int64(accessLifetime.Seconds()), now+int64(refreshLifetime.Seconds()))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return connect.NewResponse(session), nil
}
func newSession(u *pb.Account) *pb.BrowserSession {
	return &pb.BrowserSession{AccessToken: secret("dka_"), RefreshToken: secret("dkr_"), ExpiresIn: int32(accessLifetime.Seconds()), User: u}
}
func (a *authServer) Refresh(ctx context.Context, req *connect.Request[pb.RefreshRequest]) (*connect.Response[pb.BrowserSession], error) {
	token := req.Msg.RefreshToken
	if !strings.HasPrefix(token, "dkr_") || len(token) != 47 {
		return nil, invalidCredentials()
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var name string
	var mask int
	var until int64
	now := time.Now().Unix()
	err = tx.QueryRowContext(ctx, "SELECT u.username,u.roles,s.refresh_until FROM authSessions s JOIN authUsers u USING(username) WHERE s.refresh_hash=? AND s.refresh_until>? AND u.disabled=0 AND u.service_account=0 FOR UPDATE", digest(token), now).Scan(&name, &mask, &until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalidCredentials()
	}
	if err != nil {
		return nil, err
	}
	session := newSession(account(name, mask, false, false))
	session.ExpiresIn = int32(min(until-now, int64(session.ExpiresIn)))
	_, err = tx.ExecContext(ctx, "UPDATE authSessions SET access_hash=?,refresh_hash=?,access_until=? WHERE refresh_hash=?", digest(session.AccessToken), digest(session.RefreshToken), now+int64(session.ExpiresIn), digest(token))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return connect.NewResponse(session), nil
}
func (a *authServer) Logout(ctx context.Context, req *connect.Request[pb.RefreshRequest]) (*connect.Response[emptypb.Empty], error) {
	_, err := a.db.ExecContext(ctx, "DELETE FROM authSessions WHERE refresh_hash=?", digest(req.Msg.RefreshToken))
	return connect.NewResponse(&emptypb.Empty{}), err
}
