package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/protobuf/types/known/emptypb"
)

var usernamePattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$")

const (
	maxPasswordCharacters = 63
	maxPasswordBytes      = maxPasswordCharacters * utf8.UTFMax
	bcryptInputLimit      = 72
	longPasswordPrefix    = "sha256:"
)

// bcrypt accepts at most 72 bytes. Prehash longer UTF-8 passwords so every
// character contributes, and tag their stored hashes to distinguish the formats.
func longPasswordInput(password string) []byte {
	sum := sha256.Sum256([]byte("DUCK password\x00" + password))
	return []byte(base64.RawStdEncoding.EncodeToString(sum[:]))
}

func passwordHash(password string) ([]byte, error) {
	n := utf8.RuneCountInString(password)
	if !utf8.ValidString(password) || n < 6 || n > maxPasswordCharacters {
		return nil, authError(connect.CodeInvalidArgument, "Password must be 6 to 63 characters")
	}
	if len(password) <= bcryptInputLimit {
		return bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	}
	hash, err := bcrypt.GenerateFromPassword(longPasswordInput(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	return append([]byte(longPasswordPrefix), hash...), nil
}

func passwordMatches(hash []byte, password string) bool {
	if raw, tagged := bytes.CutPrefix(hash, []byte(longPasswordPrefix)); tagged {
		return bcrypt.CompareHashAndPassword(raw, longPasswordInput(password)) == nil
	}
	return bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil && len(password) <= bcryptInputLimit
}

type userReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readUsers(ctx context.Context, db userReader, locked bool) ([]*pb.Account, error) {
	query := "SELECT username,roles,disabled,service_account,revision FROM authUsers ORDER BY username"
	if locked {
		query += " FOR UPDATE"
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []*pb.Account
	for rows.Next() {
		var name, revision string
		var mask int
		var disabled, service bool
		if err := rows.Scan(&name, &mask, &disabled, &service, &revision); err != nil {
			return nil, err
		}
		user := account(name, mask, disabled, service)
		user.Revision = revision
		users = append(users, user)
	}
	return users, rows.Err()
}
func (a *authServer) ListUsers(ctx context.Context, _ *connect.Request[emptypb.Empty]) (*connect.Response[pb.Users], error) {
	users, err := readUsers(ctx, a.db, false)
	return connect.NewResponse(&pb.Users{Users: users}), err
}
func (a *authServer) SaveUser(ctx context.Context, req *connect.Request[pb.SaveUserRequest]) (*connect.Response[pb.Account], error) {
	user, err := a.mutateUser(ctx, req.Msg, false, false)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(user), nil
}
func (a *authServer) DeleteUser(ctx context.Context, req *connect.Request[pb.UserKey]) (*connect.Response[emptypb.Empty], error) {
	_, err := a.mutateUser(ctx, &pb.SaveUserRequest{User: &pb.Account{Username: req.Msg.Username, Revision: req.Msg.Revision}}, true, false)
	return connect.NewResponse(&emptypb.Empty{}), err
}

// Serialize account changes so two administrators cannot each remove the last other administrator.
func (a *authServer) mutateUser(ctx context.Context, in *pb.SaveUserRequest, remove, bootstrap bool) (*pb.Account, error) {
	u := in.User
	if u == nil || !usernamePattern.MatchString(u.Username) {
		return nil, authError(connect.CodeInvalidArgument, "Invalid username")
	}
	mask, err := roleMask(u.Roles)
	if err != nil {
		return nil, err
	}
	if u.ServiceAccount && (mask&adminRole != 0 || in.Password != "") {
		return nil, authError(connect.CodeInvalidArgument, "Service accounts use tokens and cannot administer users")
	}
	var hash []byte
	if !remove && !u.ServiceAccount && (in.Create || in.Password != "") {
		hash, err = passwordHash(in.Password)
		if err != nil {
			return nil, err
		}
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	users, err := readUsers(ctx, tx, true)
	if err != nil {
		return nil, err
	}
	var old *pb.Account
	otherAdmin := false
	for _, existing := range users {
		if existing.Username == u.Username {
			old = existing
			continue
		}
		existingMask, _ := roleMask(existing.Roles)
		if !existing.Disabled && existingMask&adminRole != 0 {
			otherAdmin = true
		}
	}
	if bootstrap && len(users) != 0 {
		return nil, authError(connect.CodeFailedPrecondition, "Bootstrap is only available for an empty user table")
	}
	switch {
	case in.Create && old != nil:
		return nil, authError(connect.CodeAlreadyExists, "Username already exists")
	case !in.Create && old == nil:
		return nil, authError(connect.CodeNotFound, "Unknown user")
	case !in.Create && (u.Revision == "" || u.Revision != old.Revision):
		return nil, authError(connect.CodeAborted, "This account changed. Reload the account and review its current settings.")
	case !remove && old != nil && old.ServiceAccount != u.ServiceAccount:
		return nil, authError(connect.CodeInvalidArgument, "Account type cannot be changed")
	case !otherAdmin && (remove || u.Disabled || mask&adminRole == 0):
		return nil, authError(connect.CodeFailedPrecondition, "Keep at least one enabled user administrator")
	}
	revision := uuid.NewString()
	switch {
	case remove:
		_, err = tx.ExecContext(ctx, "DELETE FROM authUsers WHERE username=?", u.Username)
	case in.Create:
		_, err = tx.ExecContext(ctx, "INSERT INTO authUsers(username,password_hash,roles,disabled,service_account,revision) VALUES(?,?,?,?,?,?)", u.Username, hash, mask, u.Disabled, u.ServiceAccount, revision)
	default:
		_, err = tx.ExecContext(ctx, "UPDATE authUsers SET roles=?,disabled=?,password_hash=COALESCE(?,password_hash),revision=? WHERE username=?", mask, u.Disabled, hash, revision, u.Username)
		if err == nil && (u.Disabled || hash != nil) {
			_, err = tx.ExecContext(ctx, "DELETE FROM authSessions WHERE username=?", u.Username)
			if err == nil {
				_, err = tx.ExecContext(ctx, "DELETE FROM authServiceTokens WHERE username=?", u.Username)
			}
			if err == nil {
				_, err = tx.ExecContext(ctx, "UPDATE authUsers SET failed_attempts=0,login_after=0 WHERE username=?", u.Username)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	saved := account(u.Username, mask, u.Disabled, u.ServiceAccount)
	saved.Revision = revision
	return saved, nil
}
func (a *authServer) bootstrap(ctx context.Context, name, password string) error {
	_, err := a.mutateUser(ctx, &pb.SaveUserRequest{Create: true, Password: password, User: &pb.Account{Username: name, Roles: []string{"user_admin", "configuration", "run_control"}}}, false, true)
	return err
}
func (a *authServer) CreateServiceToken(ctx context.Context, req *connect.Request[pb.CreateTokenRequest]) (*connect.Response[pb.IssuedToken], error) {
	in := req.Msg
	label := strings.TrimSpace(in.Label)
	if label == "" || utf8.RuneCountInString(label) > 100 || in.ValidDays < 1 || in.ValidDays > 36525 {
		return nil, authError(connect.CodeInvalidArgument, "Provide a label and a lifetime of 1 to 36525 days")
	}
	token := secret("dks_")
	until := time.Now().UTC().AddDate(0, 0, int(in.ValidDays)).Unix()
	result, err := a.db.ExecContext(ctx, "INSERT INTO authServiceTokens(id,token_hash,username,label,expires_at) SELECT ?,?,username,?,? FROM authUsers WHERE username=? AND service_account=1 AND disabled=0", uuid.NewString(), digest(token), label, until, in.Username)
	if err != nil {
		return nil, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, authError(connect.CodeFailedPrecondition, "Select an enabled service account")
	}
	return connect.NewResponse(&pb.IssuedToken{Token: token}), nil
}
func (a *authServer) ListServiceTokens(ctx context.Context, _ *connect.Request[emptypb.Empty]) (*connect.Response[pb.ServiceTokens], error) {
	rows, err := a.db.QueryContext(ctx, "SELECT id,username,label,expires_at FROM authServiceTokens ORDER BY username,label,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &pb.ServiceTokens{}
	for rows.Next() {
		t := &pb.ServiceToken{}
		var until int64
		if err := rows.Scan(&t.Id, &t.Username, &t.Label, &until); err != nil {
			return nil, err
		}
		t.ExpiresAt = time.Unix(until, 0).UTC().Format(time.RFC3339)
		out.Tokens = append(out.Tokens, t)
	}
	return connect.NewResponse(out), rows.Err()
}
func (a *authServer) RevokeServiceToken(ctx context.Context, req *connect.Request[pb.TokenKey]) (*connect.Response[emptypb.Empty], error) {
	_, err := a.db.ExecContext(ctx, "DELETE FROM authServiceTokens WHERE id=?", req.Msg.Id)
	return connect.NewResponse(&emptypb.Empty{}), err
}
func (a *authServer) checkInstallation(ctx context.Context) error {
	for _, query := range []string{
		"SELECT revision FROM authUsers LIMIT 0",
		"SELECT 1 FROM authSessions LIMIT 0",
		"SELECT 1 FROM authServiceTokens LIMIT 0",
	} {
		rows, err := a.db.QueryContext(ctx, query)
		if err != nil {
			return errors.New("authentication schema unavailable: apply the token_auth and auth_user_revisions migrations")
		}
		rows.Close()
	}
	var exists bool
	if err := a.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM authUsers WHERE disabled=0 AND service_account=0 AND (roles & ?)<>0)", adminRole).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errors.New("authentication requires an administrator: run the API with -bootstrap-admin first")
	}
	return nil
}
