package factoring

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// sftpClient is a thin abstraction over github.com/pkg/sftp scoped to what
// factoring providers need: dial, ensure a directory exists, write a file,
// close. Kept unexported because no caller outside this package needs raw
// SFTP — they go through Provider.
type sftpClient struct {
	ssh  *ssh.Client
	sftp *sftp.Client
}

// sftpDialer captures the connection parameters for dialSFTP. Provider
// implementations build one per SubmitBatch call — no connection pooling.
type sftpDialer struct {
	Host            string
	Port            int
	Username        string
	Password        string
	PrivateKey      []byte       // when set, sign in with this key instead of the password
	ProviderType    ProviderType // reported on AuthError; defaults to ProviderTriumphSFTP if empty
	DialTimeout     time.Duration
	HostKeyCallback ssh.HostKeyCallback // nil → any key is accepted and logged
	// HostKeyAlgorithms, when set, limits the host key types the client asks
	// for (a pinned key must be of a type the server then presents).
	HostKeyAlgorithms []string
}

func dialSFTP(ctx context.Context, d sftpDialer) (*sftpClient, error) {
	if d.Host == "" {
		return nil, errors.New("factoring/sftp: host is empty")
	}
	if d.Username == "" {
		return nil, errors.New("factoring/sftp: username is empty")
	}
	auth := ssh.Password(d.Password)
	if len(d.PrivateKey) > 0 {
		signer, err := parsePrivateKey(d.PrivateKey)
		if err != nil {
			return nil, err
		}
		auth = ssh.PublicKeys(signer)
	} else if d.Password == "" {
		return nil, errors.New("factoring/sftp: password is empty")
	}
	port := d.Port
	if port == 0 {
		port = 22
	}
	timeout := d.DialTimeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	hkcb := d.HostKeyCallback
	if hkcb == nil {
		// TODO: production deployments should pin the factor's host key. Until
		// then each connection logs the key the server showed, so it can be
		// checked with the factor and pinned.
		hkcb = acceptAndLogHostKey
	}

	cfg := &ssh.ClientConfig{
		User:              d.Username,
		Auth:              []ssh.AuthMethod{auth},
		HostKeyCallback:   hkcb,
		HostKeyAlgorithms: d.HostKeyAlgorithms,
		Timeout:           timeout,
	}

	addr := net.JoinHostPort(d.Host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: timeout}
	tcpConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, &DialError{Addr: addr, Cause: err}
	}

	sshConn, chans, reqs, err := ssh.NewClientConn(tcpConn, addr, cfg)
	if err != nil {
		_ = tcpConn.Close()
		var hkErr *HostKeyMismatchError
		if errors.As(err, &hkErr) {
			return nil, hkErr
		}
		// Only a pinned host key (callback set by the caller) turns this into a
		// host key problem; v1 and RTS keep the plain handshake error.
		if d.HostKeyCallback != nil && strings.Contains(err.Error(), "no common algorithm for host key") {
			return nil, &HostKeyMismatchError{Host: addr}
		}
		if isSSHAuthFailure(err) {
			pt := d.ProviderType
			if pt == "" {
				pt = ProviderTriumphSFTP
			}
			return nil, &AuthError{ProviderType: pt, Cause: err}
		}
		return nil, fmt.Errorf("factoring/sftp: ssh handshake %s: %w", addr, err)
	}
	sshClient := ssh.NewClient(sshConn, chans, reqs)

	sftpConn, err := sftp.NewClient(sshClient)
	if err != nil {
		_ = sshClient.Close()
		return nil, fmt.Errorf("factoring/sftp: open sftp subsystem: %w", err)
	}

	return &sftpClient{ssh: sshClient, sftp: sftpConn}, nil
}

// acceptAndLogHostKey accepts any server key and logs its public fingerprint, in
// the same words as client/sftpfile.
func acceptAndLogHostKey(hostname string, _ net.Addr, key ssh.PublicKey) error {
	slog.Warn("sftp: host key not pinned, accepting the server key",
		"host", hostname, "key_type", key.Type(), "fingerprint", ssh.FingerprintSHA256(key))
	return nil
}

// testSFTPConnection dials and immediately closes. No directory create, no
// upload — RTS treats a CSV drop as "grab and clear", so a probe must not
// write anything.
func testSFTPConnection(ctx context.Context, dial func(context.Context, sftpDialer) (sftpUploader, error), d sftpDialer) error {
	if dial == nil {
		dial = defaultSFTPDial
	}
	c, err := dial(ctx, d)
	if err != nil {
		return err
	}
	return c.Close()
}

func isSSHAuthFailure(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "unable to authenticate") ||
		strings.Contains(msg, "permission denied") ||
		strings.Contains(msg, "no supported methods remain")
}

// EnsureDir creates the remote directory and all parents if missing. No-op if
// it already exists. Factoring SFTP endpoints typically have a single inbound
// folder already provisioned per carrier, but we MkdirAll defensively.
func (c *sftpClient) EnsureDir(remoteDir string) error {
	if remoteDir == "" || remoteDir == "." || remoteDir == "/" {
		return nil
	}
	if err := c.sftp.MkdirAll(remoteDir); err != nil {
		return fmt.Errorf("factoring/sftp: mkdir %s: %w", remoteDir, err)
	}
	return nil
}

// Upload writes content to a file at remoteDir/filename. The remote file is
// created with truncation; any existing file at the same path is overwritten.
// Returns the full remote path that was written.
func (c *sftpClient) Upload(remoteDir, filename string, content []byte) (string, error) {
	remotePath := path.Join(remoteDir, filename)
	// O_WRONLY, not sftp.Create (which is O_RDWR): RTS-style write-only drop
	// boxes reject the READ flag with SSH_FX_OP_UNSUPPORTED. Nothing reads the
	// handle back, so write-only is correct for every provider.
	f, err := c.sftp.OpenFile(remotePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return "", fmt.Errorf("factoring/sftp: create %s: %w", remotePath, err)
	}
	if _, err := io.Copy(f, bytes.NewReader(content)); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("factoring/sftp: write %s: %w", remotePath, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("factoring/sftp: close %s: %w", remotePath, err)
	}
	return remotePath, nil
}

// Rename atomically moves remoteDir/from to remoteDir/to, replacing any
// existing target. Used for trigger-safe manifest drops: the manifest is
// uploaded under an inert temp name first, then renamed to its final
// spreadsheet name — so a connection drop mid-write can never leave a
// truncated file that the factor's poller would treat as a live trigger
// (RTS ingests on any *.csv/*.xlsx the moment it appears). Prefers
// POSIX rename (atomic replace); falls back to plain SFTP rename for
// servers without the posix-rename@openssh.com extension.
func (c *sftpClient) Rename(remoteDir, from, to string) error {
	fromPath := path.Join(remoteDir, from)
	toPath := path.Join(remoteDir, to)
	if err := c.sftp.PosixRename(fromPath, toPath); err != nil {
		if rerr := c.sftp.Rename(fromPath, toPath); rerr != nil {
			return fmt.Errorf("factoring/sftp: rename %s -> %s: %w", fromPath, toPath, err)
		}
	}
	return nil
}

// Remove deletes one remote file by its full path (as returned by Upload).
// A file that is already gone counts as removed.
func (c *sftpClient) Remove(remotePath string) error {
	if err := c.sftp.Remove(remotePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("factoring/sftp: remove %s: %w", remotePath, err)
	}
	return nil
}

// Size reports the size of remoteDir/filename and whether it exists. A missing
// file is (0, false, nil); any other error means the server could not tell.
func (c *sftpClient) Size(remoteDir, filename string) (int64, bool, error) {
	remotePath := path.Join(remoteDir, filename)
	fi, err := c.sftp.Stat(remotePath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("factoring/sftp: stat %s: %w", remotePath, err)
	}
	return fi.Size(), true, nil
}

// Close releases the SFTP subsystem and the underlying SSH connection. Safe
// to call on a partially-constructed client (nil-safe).
func (c *sftpClient) Close() error {
	var firstErr error
	if c.sftp != nil {
		if err := c.sftp.Close(); err != nil {
			firstErr = err
		}
	}
	if c.ssh != nil {
		if err := c.ssh.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
