package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	worker "github.com/jmbenlloch/next_duck/rpc/control"
	"github.com/jmbenlloch/next_duck/rpc/control/controlconnect"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type restartTarget struct {
	index                int
	name, host, role, ip string
	port                 int32
	state, slot, detail  string
	owner, previousBoot  string
	recoverUnresponsive  bool
	profile              string
	remote               remoteCommand
}
type remoteCommand func(context.Context, string, string) (string, error)
type saveTarget func(restartTarget, string, string) error

var restartHostLabel = regexp.MustCompile(`^[a-zA-Z0-9_]([a-zA-Z0-9_-]{0,61}[a-zA-Z0-9_])?$`)

func validateRestartSSHHost(host string) error {
	if host == "" {
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
		return nil
	}
	name := strings.TrimSuffix(host, ".")
	if len(name) > 253 {
		return errors.New("restart_ssh_host exceeds the DNS hostname length limit")
	}
	for _, label := range strings.Split(name, ".") {
		if !restartHostLabel.MatchString(label) {
			return errors.New("restart_ssh_host must be a hostname or IP address")
		}
	}
	return nil
}

func restartHostKey(host string) string {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func (t restartTarget) inspect(ctx context.Context) (*worker.WorkerObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	addr := net.JoinHostPort(t.ip, strconv.Itoa(int(t.port)))
	client := controlconnect.NewLifecycleWorkerV2Client(http.DefaultClient, "http://"+addr)
	r, err := client.Inspect(ctx, connect.NewRequest(&worker.InspectRequest{}))
	if err != nil {
		return nil, err
	}
	o := r.Msg
	if o.Name != t.name || o.Role != t.role || !validID(o.Slot) {
		return nil, errors.New("unexpected worker identity or slot")
	}
	return o, nil
}

func idleWorker(o *worker.WorkerObservation) bool {
	return o.State == "INITIALIZED" && o.RunInstanceId == ""
}

const composeProject = "docker compose --project-directory /home/duck/duck-daq -p duck-daq"

// Commands are selected exclusively from the supported profiles and roles.
func restartCommands(profile, role string) (restart, inspect string, err error) {
	if role != "gdc" && role != "ldc" {
		return "", "", fmt.Errorf("unsupported service %q", role)
	}
	switch profile {
	case "", "next100":
		return composeProject + " restart " + role, composeProject + " ps --all --format '{{.State}}' " + role, nil
	case "duck-prod":
		name := "duck-prod-" + role + "-1"
		return "docker container restart " + name, "docker container inspect --format '{{.State.Status}}' " + name, nil
	case "legacy":
		return "/home/dateuser/duck/restart_" + role + ".sh", "", nil
	default:
		return "", "", fmt.Errorf("unknown restart profile %q", profile)
	}
}

// A running container whose RPC endpoint is down needs an independent process
// identity. A lost SSH reply followed by the old endpoint recovering is ambiguous.
func (t restartTarget) containerStart(ctx context.Context) (string, error) {
	if _, _, err := restartCommands(t.profile, t.role); err != nil {
		return "", err
	}
	var container string
	switch t.profile {
	case "", "next100":
		container = `"$(` + composeProject + " ps --all --quiet " + t.role + `)"`
	case "duck-prod":
		container = "duck-prod-" + t.role + "-1"
	default:
		return "", errors.New("this restart profile cannot verify a container start time")
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	value, err := t.remote(probe, t.host, "docker container inspect --format '{{.State.StartedAt}}' "+container)
	if err != nil {
		return "", err
	}
	start, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || start.IsZero() {
		return "", fmt.Errorf("invalid container start time %q", value)
	}
	return start.UTC().Format(time.RFC3339Nano), nil
}

func (t *restartTarget) preflight(ctx context.Context, remote remoteCommand, profile string) (string, error) {
	_, cmd, err := restartCommands(profile, t.role)
	if err != nil {
		return "", err
	}
	o, err := t.inspect(ctx)
	if err == nil {
		if idleWorker(o) || (t.owner != "" && o.RunInstanceId == t.owner) {
			return o.Slot, nil
		}
		return "", fmt.Errorf("worker is %s with run instance %q", o.State, o.RunInstanceId)
	}
	code := connect.CodeOf(err)
	if cmd == "" || (code != connect.CodeUnavailable && code != connect.CodeDeadlineExceeded) {
		return "", err
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	state, err := remote(probe, t.host, cmd)
	if err != nil {
		return "", fmt.Errorf("cannot verify stopped container: %w", err)
	}
	switch state {
	case "exited", "created":
		return "", nil
	case "running":
		if t.recoverUnresponsive {
			t.remote, t.profile = remote, profile
			t.previousBoot, err = t.containerStart(ctx)
			return "", err
		}
	}
	return "", fmt.Errorf("worker unreachable and container state %q does not confirm it has stopped", state)
}

func (t restartTarget) checkReplacement(ctx context.Context) error {
	o, err := t.inspect(ctx)
	if err != nil {
		return err
	}
	if !idleWorker(o) {
		return fmt.Errorf("worker is %s with run instance %q", o.State, o.RunInstanceId)
	}
	if o.Slot == t.slot {
		return errors.New("worker still has its previous idle slot")
	}
	if t.previousBoot != "" {
		boot, err := t.containerStart(ctx)
		if err != nil {
			return err
		}
		if boot == t.previousBoot {
			return errors.New("container still has its previous start time")
		}
	}
	return nil
}

func (t restartTarget) waitForReplacement(ctx context.Context) error {
	for {
		err := t.checkReplacement(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("restart unconfirmed: %w: %v", ctx.Err(), err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func restartFleet(ctx context.Context, targets []restartTarget, save saveTarget, remote remoteCommand) error {
	if remote == nil {
		remote = runRestartSSH
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	profile := os.Getenv("DUCK_RESTART_PROFILE")
	for i := range targets {
		targets[i].remote, targets[i].profile = remote, profile
	}
	for _, t := range targets {
		if t.state != "queued" {
			// Dispatch has already started or preflight failed. Only reconcile
			// the journal on later passes, including after an executor exits.
			return reconcileRestart(ctx, targets, save)
		}
	}
	for i, t := range targets {
		slot, err := targets[i].preflight(ctx, remote, profile)
		if err != nil {
			if e := save(t, "failed", "preflight: "+err.Error()); e != nil {
				return e
			}
			for j, other := range targets {
				if j != i {
					if e := save(other, "skipped", "preflight failed for "+t.name); e != nil {
						return e
					}
				}
			}
			return nil
		}
		targets[i].slot = slot
	}
	byHost := make(map[string][]restartTarget)
	for _, t := range targets {
		host := restartHostKey(t.host)
		byHost[host] = append(byHost[host], t)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 3)
	failures := make(chan error, len(byHost))
	for _, group := range byHost {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			var skipReason string
			for _, t := range group {
				if err := ctx.Err(); err != nil {
					skipReason = err.Error()
				}
				if skipReason != "" {
					if e := save(t, "skipped", skipReason); e != nil {
						failures <- e
						return
					}
					continue
				}
				if err := save(t, "restarting", ""); err != nil {
					failures <- err
					cancel()
					return
				}
				t.state = "restarting"
				state, detail := t.restartAndVerify(ctx, remote, profile)
				if state == "unconfirmed" {
					skipReason = "restart of " + t.name + " on this SSH host is unconfirmed"
				}
				if err := save(t, state, detail); err != nil {
					failures <- err
					cancel()
					return
				}
			}
		}()
	}
	wg.Wait()
	close(failures)
	return <-failures
}

func (t restartTarget) restartAndVerify(ctx context.Context, remote remoteCommand, profile string) (string, string) {
	cmd, _, err := restartCommands(profile, t.role)
	if err != nil {
		return "failed", err.Error()
	}
	command, cancel := context.WithTimeout(ctx, 30*time.Second)
	_, commandErr := remote(command, t.host, cmd)
	cancel()
	if errors.Is(commandErr, errNotDispatched) {
		return "failed", commandErr.Error()
	}
	// A lost SSH acknowledgement can follow a successful restart. Observe the
	// worker in a separate window without issuing a second command.
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := t.waitForReplacement(probe); err != nil {
		return "unconfirmed", errors.Join(commandErr, err).Error()
	}
	if commandErr != nil {
		return "ready", "verified replacement after SSH error: " + commandErr.Error()
	}
	return "ready", ""
}

func reconcileRestart(ctx context.Context, targets []restartTarget, save saveTarget) error {
	for _, t := range targets {
		switch t.state {
		case "queued":
			if err := save(t, "skipped", "previous executor interrupted before dispatch"); err != nil {
				return err
			}
		case "restarting", "unconfirmed":
			// The driver polls again until this exact worker has a new idle slot.
			// An observation timeout cannot cancel an already-dispatched command.
			err := t.checkReplacement(ctx)
			if err == nil {
				if err := save(t, "ready", "verified replacement during reconciliation"); err != nil {
					return err
				}
			} else if t.state == "restarting" {
				if err := save(t, "unconfirmed", err.Error()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

var errNotDispatched = errors.New("SSH command was not dispatched")

func runRestartSSH(ctx context.Context, host, cmd string) (output string, err error) {
	// Setup failures are definitive. Once an exec request is attempted, a
	// transport error can mean its acknowledgement was lost.
	attempted := false
	defer func() {
		if err != nil && !attempted {
			err = fmt.Errorf("%w: %w", errNotDispatched, err)
		}
	}()
	user := os.Getenv("DUCK_RESTART_USER")
	if user == "" {
		user = "dateuser"
		if profile := os.Getenv("DUCK_RESTART_PROFILE"); profile == "" || profile == "next100" {
			user = "duck"
		}
	}
	dir := os.Getenv("DUCK_RESTART_SSH_DIR")
	if dir == "" {
		dir = filepath.Join(os.Getenv("HOME"), ".ssh")
	}
	key, err := os.ReadFile(filepath.Join(dir, "id_rsa"))
	if err != nil {
		return "", err
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return "", err
	}
	verify, err := knownhosts.New(filepath.Join(dir, "known_hosts"))
	if err != nil {
		return "", err
	}
	port := os.Getenv("DUCK_RESTART_SSH_PORT")
	if port == "" {
		port = "22"
	}
	addr := net.JoinHostPort(host, port)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return "", err
		}
	}
	c, ch, req, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: verify})
	if err != nil {
		return "", err
	}
	client := ssh.NewClient(c, ch, req)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	attempted = true
	out, err := session.Output(cmd)
	return strings.TrimSpace(string(out)), err
}
