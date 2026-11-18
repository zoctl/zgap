package kube

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Config is how to reach one cluster: a kubeconfig context, resolved.
type Config struct {
	Server string
	// Namespace is the context's, for namespaced objects that name none.
	Namespace  string
	CA         []byte // PEM
	Insecure   bool
	ServerName string
	// CertPEM and KeyPEM are a client certificate.
	CertPEM, KeyPEM    []byte
	Token              string
	Username, Password string
	// Exec is a credential plugin, run before the first request.
	Exec *Exec
}

// Exec is a kubeconfig exec credential plugin, such as the one a cloud's
// CLI writes.
type Exec struct {
	APIVersion  string
	Command     string
	Args        []string
	Env         []string // NAME=value, added to zgap's environment
	InstallHint string
}

type kubeconfig struct {
	CurrentContext string `yaml:"current-context"`
	Clusters       []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Server                   string `yaml:"server"`
			CertificateAuthority     string `yaml:"certificate-authority"`
			CertificateAuthorityData string `yaml:"certificate-authority-data"`
			InsecureSkipTLSVerify    bool   `yaml:"insecure-skip-tls-verify"`
			TLSServerName            string `yaml:"tls-server-name"`
			ProxyURL                 string `yaml:"proxy-url"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
	Users []struct {
		Name string `yaml:"name"`
		User struct {
			ClientCertificate     string `yaml:"client-certificate"`
			ClientCertificateData string `yaml:"client-certificate-data"`
			ClientKey             string `yaml:"client-key"`
			ClientKeyData         string `yaml:"client-key-data"`
			Token                 string `yaml:"token"`
			TokenFile             string `yaml:"tokenFile"`
			Username              string `yaml:"username"`
			Password              string `yaml:"password"`
			Exec                  *struct {
				APIVersion string   `yaml:"apiVersion"`
				Command    string   `yaml:"command"`
				Args       []string `yaml:"args"`
				Env        []struct {
					Name  string `yaml:"name"`
					Value string `yaml:"value"`
				} `yaml:"env"`
				InstallHint string `yaml:"installHint"`
			} `yaml:"exec"`
			AuthProvider any `yaml:"auth-provider"`
		} `yaml:"user"`
	} `yaml:"users"`
	Contexts []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster   string `yaml:"cluster"`
			User      string `yaml:"user"`
			Namespace string `yaml:"namespace"`
		} `yaml:"context"`
	} `yaml:"contexts"`
}

// KubeconfigFiles are the kubeconfigs kubectl reads: those $KUBECONFIG
// lists, else ~/.kube/config.
func KubeconfigFiles() []string {
	if env := os.Getenv("KUBECONFIG"); env != "" {
		var out []string
		for _, f := range filepath.SplitList(env) {
			if f != "" {
				out = append(out, f)
			}
		}
		return out
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(home, ".kube", "config")}
}

// entry is a named kubeconfig entry with the directory of the file it
// came from, which its relative paths are relative to.
type entry[T any] struct {
	v   T
	dir string
}

// LoadConfig resolves a context from kubeconfig files the way kubectl
// merges them: the first file to name a cluster, user or context wins,
// and the first current-context is the default. Files that don't exist
// are skipped. context picks another context.
func LoadConfig(files []string, context string) (*Config, error) {
	type clusterT = struct {
		Server, CA, CAData, ServerName, Proxy string
		Insecure                              bool
	}
	clusters := map[string]entry[clusterT]{}
	contexts := map[string]struct{ cluster, user, ns string }{}
	current := ""
	var raws []kubeconfig
	var dirs []string
	read := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var k kubeconfig
		if err := yaml.Unmarshal(b, &k); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		read++
		raws = append(raws, k)
		dirs = append(dirs, filepath.Dir(f))
		if current == "" {
			current = k.CurrentContext
		}
		for _, c := range k.Clusters {
			if _, ok := clusters[c.Name]; !ok {
				cl := c.Cluster
				clusters[c.Name] = entry[clusterT]{clusterT{cl.Server, cl.CertificateAuthority, cl.CertificateAuthorityData, cl.TLSServerName, cl.ProxyURL, cl.InsecureSkipTLSVerify}, filepath.Dir(f)}
			}
		}
		for _, c := range k.Contexts {
			if _, ok := contexts[c.Name]; !ok {
				contexts[c.Name] = struct{ cluster, user, ns string }{c.Context.Cluster, c.Context.User, c.Context.Namespace}
			}
		}
	}
	if read == 0 {
		return nil, fmt.Errorf("no kubeconfig: none of %s exists (set KUBECONFIG or pass --kubeconfig)", strings.Join(files, ", "))
	}
	if context == "" {
		context = current
	}
	if context == "" {
		return nil, fmt.Errorf("the kubeconfig has no current-context: pass --kube-context")
	}
	ctx, ok := contexts[context]
	if !ok {
		return nil, fmt.Errorf("no context %q in the kubeconfig", context)
	}
	cl, ok := clusters[ctx.cluster]
	if !ok {
		return nil, fmt.Errorf("context %s: no cluster %q in the kubeconfig", context, ctx.cluster)
	}
	if cl.v.Server == "" {
		return nil, fmt.Errorf("cluster %s has no server", ctx.cluster)
	}
	if cl.v.Proxy != "" {
		return nil, fmt.Errorf("cluster %s: proxy-url isn't supported, set HTTPS_PROXY instead", ctx.cluster)
	}
	c := &Config{Server: strings.TrimRight(cl.v.Server, "/"), Namespace: ctx.ns, Insecure: cl.v.Insecure, ServerName: cl.v.ServerName}
	var err error
	if c.CA, err = dataOrFile(cl.v.CAData, cl.v.CA, cl.dir); err != nil {
		return nil, fmt.Errorf("cluster %s: certificate-authority: %w", ctx.cluster, err)
	}
	if ctx.user == "" {
		return c, nil
	}
	// Users are looked up in file order, so the first file to name one
	// wins as well.
	for i, k := range raws {
		for _, u := range k.Users {
			if u.Name != ctx.user {
				continue
			}
			us, dir := u.User, dirs[i]
			if us.AuthProvider != nil {
				return nil, fmt.Errorf("user %s: auth-provider plugins are gone from Kubernetes, use exec", ctx.user)
			}
			if c.CertPEM, err = dataOrFile(us.ClientCertificateData, us.ClientCertificate, dir); err != nil {
				return nil, fmt.Errorf("user %s: client-certificate: %w", ctx.user, err)
			}
			if c.KeyPEM, err = dataOrFile(us.ClientKeyData, us.ClientKey, dir); err != nil {
				return nil, fmt.Errorf("user %s: client-key: %w", ctx.user, err)
			}
			c.Token, c.Username, c.Password = us.Token, us.Username, us.Password
			if c.Token == "" && us.TokenFile != "" {
				b, err := os.ReadFile(abs(us.TokenFile, dir))
				if err != nil {
					return nil, fmt.Errorf("user %s: tokenFile: %w", ctx.user, err)
				}
				c.Token = strings.TrimSpace(string(b))
			}
			if e := us.Exec; e != nil {
				x := &Exec{APIVersion: e.APIVersion, Command: e.Command, Args: e.Args, InstallHint: e.InstallHint}
				if strings.ContainsRune(x.Command, filepath.Separator) {
					x.Command = abs(x.Command, dir)
				}
				for _, kv := range e.Env {
					x.Env = append(x.Env, kv.Name+"="+kv.Value)
				}
				c.Exec = x
			}
			return c, nil
		}
	}
	return nil, fmt.Errorf("context %s: no user %q in the kubeconfig", context, ctx.user)
}

func abs(p, dir string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

func dataOrFile(data, file, dir string) ([]byte, error) {
	if data != "" {
		return base64.StdEncoding.DecodeString(strings.TrimSpace(data))
	}
	if file != "" {
		return os.ReadFile(abs(file, dir))
	}
	return nil, nil
}
