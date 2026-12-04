// Package sshtarget runs deploys on a host over SSH, reading ssh_config,
// the agent and ~/.ssh keys the way ssh does. Host keys come from
// known_hosts only. It is the one package that needs golang.org/x/crypto.
package sshtarget

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zoctl/zgap/target"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

var _ target.Target = (*SSH)(nil)

// Options configure Dial. Zero values read ~/.ssh the way ssh does.
type Options struct {
	// IdentityFiles are private keys to offer besides the agent's. Empty
	// means IdentityFile from ssh_config, else id_ed25519, id_ecdsa, id_rsa.
	IdentityFiles []string
	// KnownHosts defaults to ~/.ssh/known_hosts.
	KnownHosts string
	// ConfigFile defaults to ~/.ssh/config.
	ConfigFile string
	Timeout    time.Duration

	// For tests.
	Dial            func(ctx context.Context, network, addr string) (net.Conn, error)
	HostKeyCallback ssh.HostKeyCallback
	Signers         []ssh.Signer
}

// SSH runs scripts on a host over SSH.
type SSH struct {
	name   string
	client *ssh.Client
}

// Destination is a parsed [ssh://][user@]host[:port].
type Destination struct {
	User, Host string
	Port       int
}

// ParseDestination parses [ssh://][user@]host[:port]. IPv6 addresses need
// brackets.
func ParseDestination(s string) (Destination, error) {
	raw := strings.TrimPrefix(s, "ssh://")
	u, err := url.Parse("ssh://" + raw)
	if err != nil || u.Hostname() == "" || (u.Path != "" && u.Path != "/") {
		return Destination{}, fmt.Errorf("target %q: want [ssh://][user@]host[:port]", s)
	}
	d := Destination{User: u.User.Username(), Host: u.Hostname()}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return Destination{}, fmt.Errorf("target %q: bad port", s)
		}
		d.Port = n
	}
	return d, nil
}

// Dial connects to dest, applying HostName, User, Port and IdentityFile
// from ssh_config. Host keys must already be in known_hosts.
func Dial(ctx context.Context, dest string, o Options) (*SSH, error) {
	d, err := ParseDestination(dest)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	cfgFile := o.ConfigFile
	if cfgFile == "" {
		cfgFile = filepath.Join(home, ".ssh", "config")
	}
	hc := readSSHConfig(cfgFile, d.Host, home)
	host := d.Host
	if hc.HostName != "" {
		host = hc.HostName
	}
	localUser := ""
	if u, err := user.Current(); err == nil {
		localUser = u.Username
	}
	if d.User == "" {
		d.User = hc.User
	}
	if d.User == "" {
		d.User = localUser
	}
	if d.Port == 0 && hc.Port != "" {
		n, err := strconv.Atoi(hc.Port)
		if err != nil || n <= 0 || n > 65535 {
			return nil, fmt.Errorf("ssh %s: %s: Port %q is not a port", dest, cfgFile, hc.Port)
		}
		d.Port = n
	}
	if d.Port == 0 {
		d.Port = 22
	}
	addr := net.JoinHostPort(host, strconv.Itoa(d.Port))

	timeout := o.Timeout
	if timeout == 0 {
		timeout = 20 * time.Second
	}
	cfg := &ssh.ClientConfig{User: d.User, Timeout: timeout}

	signers := o.Signers
	if signers == nil {
		files := o.IdentityFiles
		if len(files) == 0 {
			for _, f := range hc.IdentityFiles {
				files = append(files, identityFile(f, home, host, d.Host, d.User, localUser))
			}
		}
		if len(files) == 0 {
			for _, n := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
				files = append(files, filepath.Join(home, ".ssh", n))
			}
		}
		signers, err = loadSigners(files, len(o.IdentityFiles) > 0)
		if err != nil {
			return nil, err
		}
	}
	var agentSigners func() ([]ssh.Signer, error)
	if o.Signers == nil {
		if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
			if c, err := net.Dial("unix", sock); err == nil {
				defer c.Close()
				agentSigners = agent.NewClient(c).Signers
			}
		}
	}
	if len(signers) == 0 && agentSigners == nil {
		return nil, fmt.Errorf("ssh %s: no keys: start ssh-agent or pass --identity", dest)
	}
	// One publickey method holding every key: the client tries each
	// method name once, so a second publickey method would never run.
	cfg.Auth = []ssh.AuthMethod{ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
		all := append([]ssh.Signer{}, signers...)
		if agentSigners != nil {
			if a, err := agentSigners(); err == nil {
				all = append(a, all...)
			}
		}
		return all, nil
	})}

	if o.HostKeyCallback != nil {
		cfg.HostKeyCallback = o.HostKeyCallback
	} else {
		kh := o.KnownHosts
		if kh == "" {
			kh = filepath.Join(home, ".ssh", "known_hosts")
		}
		cb, err := knownhosts.New(kh)
		if err != nil {
			return nil, fmt.Errorf("ssh %s: %w", dest, err)
		}
		cfg.HostKeyAlgorithms = hostKeyAlgorithms(cb, addr, d.Port)
		cfg.HostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			err := cb(hostname, remote, key)
			var ke *knownhosts.KeyError
			if errors.As(err, &ke) && len(ke.Want) == 0 {
				return fmt.Errorf("%s is not in %s: ssh to it once to trust its host key", hostname, kh)
			}
			return err
		}
	}

	dial := o.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: timeout}).DialContext
	}
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("ssh %s: %w", dest, err)
	}
	conn.SetDeadline(time.Now().Add(timeout))
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("ssh %s: %w", dest, err)
	}
	conn.SetDeadline(time.Time{})
	return &SSH{name: d.User + "@" + addr, client: ssh.NewClient(c, chans, reqs)}, nil
}

func loadSigners(files []string, explicit bool) ([]ssh.Signer, error) {
	var out []ssh.Signer
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			if explicit {
				return nil, err
			}
			continue
		}
		s, err := ssh.ParsePrivateKey(b)
		if err != nil {
			var pm *ssh.PassphraseMissingError
			if errors.As(err, &pm) && !explicit {
				continue // the agent probably holds it
			}
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, s)
	}
	return out, nil
}

// hostKeyAlgorithms asks known_hosts which key types it has for addr, so
// the server is asked for one of those instead of whatever it prefers.
func hostKeyAlgorithms(cb ssh.HostKeyCallback, addr string, port int) []string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}
	probe, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil
	}
	var ke *knownhosts.KeyError
	if !errors.As(cb(addr, &net.TCPAddr{IP: net.IPv4zero, Port: port}, probe), &ke) {
		return nil
	}
	var algos []string
	seen := map[string]bool{}
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			algos = append(algos, a)
		}
	}
	for _, w := range ke.Want {
		t := w.Key.Type()
		if t == ssh.KeyAlgoRSA {
			add(ssh.KeyAlgoRSASHA512)
			add(ssh.KeyAlgoRSASHA256)
		}
		add(t)
	}
	return algos
}

// Name is user@host:port.
func (s *SSH) Name() string { return s.name }

// Run runs sh -c script on the host. The script is passed to sh so the
// login shell, whatever it is, doesn't parse it.
func (s *SSH) Run(ctx context.Context, script string, stdin io.Reader, stdout, stderr io.Writer) error {
	sess, err := s.client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	sess.Stdin = stdin
	sess.Stdout = stdout
	sess.Stderr = stderr
	done := make(chan error, 1)
	go func() { done <- sess.Run("sh -c " + target.Quote(script)) }()
	select {
	case err := <-done:
		var ee *ssh.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("exit status %d", ee.ExitStatus())
		}
		return err
	case <-ctx.Done():
		sess.Signal(ssh.SIGKILL)
		return ctx.Err()
	}
}

// Close closes the connection.
func (s *SSH) Close() error { return s.client.Close() }
