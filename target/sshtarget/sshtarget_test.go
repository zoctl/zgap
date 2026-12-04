//go:build unix

package sshtarget

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/zoctl/zgap/target"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// testTargets runs a test against an SSH target whose server runs commands
// here.
func testTargets(t *testing.T, fn func(t *testing.T, tg target.Target)) {
	t.Run("ssh", func(t *testing.T) {
		tg := dialTestSSH(t)
		defer tg.Close()
		fn(t, tg)
	})
}

func TestWriteFile(t *testing.T) {
	testTargets(t, func(t *testing.T, tg target.Target) {
		name := filepath.Join(t.TempDir(), "a dir", "it's.conf")
		if err := target.WriteFile(context.Background(), tg, name, 0o640, strings.NewReader("hello\n")); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(name)
		st, _ := os.Stat(name)
		if err != nil || string(b) != "hello\n" || st.Mode().Perm() != 0o640 {
			t.Fatalf("got %q %v %v", b, st.Mode(), err)
		}
		if err := target.WriteFile(context.Background(), tg, name, 0o644, strings.NewReader("again\n")); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(name); string(b) != "again\n" {
			t.Fatalf("overwrite: %q", b)
		}
		if _, err := os.Stat(name + ".zgap-tmp"); !os.IsNotExist(err) {
			t.Fatal("left the temporary file behind")
		}
		if err := target.WriteFile(context.Background(), tg, "relative", 0o644, strings.NewReader("")); err == nil {
			t.Fatal("wrote a relative path")
		}
		dir := filepath.Join(t.TempDir(), "taken")
		os.Mkdir(dir, 0o755)
		if err := target.WriteFile(context.Background(), tg, dir, 0o644, strings.NewReader("x")); err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("onto a directory: %v", err)
		}
	})
}

func TestUntar(t *testing.T) {
	testTargets(t, func(t *testing.T, tg target.Target) {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "sub/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.WriteHeader(&tar.Header{Name: "sub/run.sh", Typeflag: tar.TypeReg, Mode: 0o755, Size: 3})
		tw.Write([]byte("hi\n"))
		tw.Close()
		dir := filepath.Join(t.TempDir(), "out")
		if err := target.Untar(context.Background(), tg, dir, &buf); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(dir, "sub", "run.sh"))
		if err != nil || st.Mode().Perm()&0o100 == 0 {
			t.Fatalf("%v %v", st, err)
		}
	})
}

func TestRunReportsExitStatus(t *testing.T) {
	testTargets(t, func(t *testing.T, tg target.Target) {
		var stderr bytes.Buffer
		err := tg.Run(context.Background(), "echo oops >&2; exit 3", nil, io.Discard, &stderr)
		if err == nil || !strings.Contains(err.Error(), "exit status 3") || stderr.String() != "oops\n" {
			t.Fatalf("got %v, stderr %q", err, stderr.String())
		}
	})
}

func TestParseDestination(t *testing.T) {
	for in, want := range map[string]Destination{
		"host":                  {Host: "host"},
		"ops@host":              {User: "ops", Host: "host"},
		"ssh://ops@10.0.0.5:22": {User: "ops", Host: "10.0.0.5", Port: 22},
		"[fe80::1]:2222":        {Host: "fe80::1", Port: 2222},
	} {
		got, err := ParseDestination(in)
		if err != nil || got != want {
			t.Errorf("%s: got %+v %v, want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "host:0", "host:x", "host/path"} {
		if _, err := ParseDestination(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestReadSSHConfig(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config")
	os.WriteFile(file, []byte(`
# comment
Host edge-*  !edge-skip
  HostName %h.internal
  User=ops
  IdentityFile ~/.ssh/edge

Match host foo
  User nobody

Host *
  User fallback
  Port 2200
  IdentityFile "%d/.ssh/id_all"
`), 0o600)
	hc := readSSHConfig(file, "edge-1", "/home/me")
	if hc.HostName != "edge-1.internal" || hc.User != "ops" || hc.Port != "2200" ||
		strings.Join(hc.IdentityFiles, ",") != "~/.ssh/edge,%d/.ssh/id_all" {
		t.Fatalf("edge-1: %+v", hc)
	}
	if hc := readSSHConfig(file, "edge-skip", "/home/me"); hc.HostName != "" || hc.User != "fallback" {
		t.Fatalf("edge-skip: %+v", hc)
	}
}

func TestHostKeyAlgorithmsFromKnownHosts(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewPublicKey(pub)
	file := filepath.Join(t.TempDir(), "known_hosts")
	line := "[box.test]:2222 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) + "\n"
	os.WriteFile(file, []byte(line), 0o600)
	cb, err := knownhosts.New(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := hostKeyAlgorithms(cb, "box.test:2222", 2222); len(got) != 1 || got[0] != ssh.KeyAlgoED25519 {
		t.Fatalf("got %v", got)
	}
	if got := hostKeyAlgorithms(cb, "other.test:22", 22); len(got) != 0 {
		t.Fatalf("unknown host: %v", got)
	}
}

// socketPair is a connected pair of Unix sockets. Unlike net.Pipe it
// buffers, which SSH needs: both sides send their version line first.
func socketPair(t *testing.T) (net.Conn, net.Conn) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conns := make([]net.Conn, 2)
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), fmt.Sprintf("socketpair-%d", i))
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
	}
	return conns[0], conns[1]
}

// dialTestSSH starts an SSH server over a socket pair that runs exec
// requests with sh here, and connects to it with a fixed host key.
func dialTestSSH(t *testing.T) *SSH {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)
	_, clientPriv, _ := ed25519.GenerateKey(rand.Reader)
	clientSigner, _ := ssh.NewSignerFromKey(clientPriv)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if bytes.Equal(k.Marshal(), clientSigner.PublicKey().Marshal()) {
			return nil, nil
		}
		return nil, fmt.Errorf("unknown key")
	}}
	cfg.AddHostKey(hostSigner)
	s, err := Dial(context.Background(), "tester@box.test:2222", Options{
		ConfigFile:      filepath.Join(t.TempDir(), "none"),
		Signers:         []ssh.Signer{clientSigner},
		HostKeyCallback: ssh.FixedHostKey(hostSigner.PublicKey()),
		Dial: func(context.Context, string, string) (net.Conn, error) {
			c, srv := socketPair(t)
			go serveSSH(srv, cfg)
			return c, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.Name() != "tester@box.test:2222" {
		t.Fatalf("name %q", s.Name())
	}
	return s
}

func serveSSH(c net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range creqs {
				if req.Type != "exec" {
					req.Reply(false, nil)
					continue
				}
				n := binary.BigEndian.Uint32(req.Payload)
				command := string(req.Payload[4 : 4+n])
				req.Reply(true, nil)
				cmd := exec.Command("sh", "-c", command)
				cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
				code := 0
				if err := cmd.Run(); err != nil {
					code = 1
					if ee, ok := err.(*exec.ExitError); ok {
						code = ee.ExitCode()
					}
				}
				ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, uint32(code)))
				ch.Close()
			}
		}()
	}
}

func TestIdentityFileTokens(t *testing.T) {
	for in, want := range map[string]string{
		"~/.ssh/edge":            "/home/me/.ssh/edge",
		"%d/.ssh/id_%r@%h":       "/home/me/.ssh/id_ops@edge-1.internal",
		"~/.ssh/%n-%u":           "/home/me/.ssh/edge-1-me",
		"/keys/100%%-%x":         "/keys/100%-%x",
		"/keys/trailing%":        "/keys/trailing%",
		"/keys/%h":               "/keys/edge-1.internal",
		"/keys/no-tokens-at-all": "/keys/no-tokens-at-all",
	} {
		if got := identityFile(in, "/home/me", "edge-1.internal", "edge-1", "ops", "me"); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestDialRefusesBadConfigPort(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config")
	os.WriteFile(file, []byte("Host box\n  Port twenty-two\n"), 0o600)
	signer, _ := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)))
	_, err := Dial(context.Background(), "box", Options{ConfigFile: file, Signers: []ssh.Signer{signer},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("dialed with a bad port")
			return nil, nil
		}})
	if err == nil || !strings.Contains(err.Error(), `Port "twenty-two" is not a port`) {
		t.Fatalf("got %v", err)
	}
}
