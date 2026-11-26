package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// This loopback server accepts the exec request as data; it never runs a shell.
func TestNext100RestartSSH(t *testing.T) {
	newKey := func() (ed25519.PrivateKey, ssh.Signer) {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		signer, err := ssh.NewSignerFromKey(key)
		require.NoError(t, err)
		return key, signer
	}
	clientKey, clientSigner := newKey()
	_, hostSigner := newKey()
	dir := t.TempDir()
	block, err := ssh.MarshalPrivateKey(clientKey, "fixture")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "id_rsa"), pem.EncodeToMemory(block), 0600))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(knownhosts.Line([]string{listener.Addr().String()}, hostSigner.PublicKey())+"\n"), 0600))
	host, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	t.Setenv("DUCK_RESTART_SSH_DIR", dir)
	t.Setenv("DUCK_RESTART_SSH_PORT", port)
	t.Setenv("DUCK_RESTART_PROFILE", "")
	t.Setenv("DUCK_RESTART_USER", "")
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if c.User() != "duck" || ssh.FingerprintSHA256(k) != ssh.FingerprintSHA256(clientSigner.PublicKey()) {
			return nil, errors.New("unexpected test account or key")
		}
		return nil, nil
	}}
	cfg.AddHostKey(hostSigner)
	received := make(chan string, 1)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		server, channels, requests, err := ssh.NewServerConn(c, cfg)
		if err != nil {
			return
		}
		defer server.Close()
		go ssh.DiscardRequests(requests)
		for next := range channels {
			ch, reqs, err := next.Accept()
			if err != nil {
				return
			}
			for req := range reqs {
				var cmd struct{ Command string }
				if req.Type != "exec" || ssh.Unmarshal(req.Payload, &cmd) != nil {
					_ = req.Reply(false, nil)
					continue
				}
				received <- cmd.Command
				_ = req.Reply(true, nil)
				_, _ = io.WriteString(ch, "ok\n")
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				_ = ch.Close()
				break
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd, _, err := restartCommands("", "gdc")
	require.NoError(t, err)
	out, err := runRestartSSH(ctx, host, cmd)
	require.NoError(t, err)
	require.Equal(t, "ok", out)
	require.Equal(t, "docker compose --project-directory /home/duck/duck-daq -p duck-daq restart gdc", <-received)
}
