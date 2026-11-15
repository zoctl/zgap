package oci

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DockerConfig reads credentials the way docker login stores them:
// $DOCKER_CONFIG/config.json or ~/.docker/config.json, with auths entries,
// credHelpers and a credsStore helper.
func DockerConfig() Credentials {
	dir := os.Getenv("DOCKER_CONFIG")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return func(string) (string, string, bool) { return "", "", false }
		}
		dir = filepath.Join(home, ".docker")
	}
	return DockerConfigFile(filepath.Join(dir, "config.json"))
}

// DockerConfigFile reads credentials from one docker config file.
func DockerConfigFile(file string) Credentials {
	return func(registry string) (string, string, bool) {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", "", false
		}
		var cfg struct {
			Auths map[string]struct {
				Auth     string `json:"auth"`
				Username string `json:"username"`
				Password string `json:"password"`
			} `json:"auths"`
			CredHelpers map[string]string `json:"credHelpers"`
			CredsStore  string            `json:"credsStore"`
		}
		if json.Unmarshal(b, &cfg) != nil {
			return "", "", false
		}
		keys := []string{registry, "https://" + registry, "http://" + registry}
		if registry == DockerHub {
			keys = []string{"https://index.docker.io/v1/", "index.docker.io", "docker.io", "registry-1.docker.io"}
		}
		for _, k := range keys {
			if h := cfg.CredHelpers[k]; h != "" {
				return credHelper(h, k)
			}
		}
		for _, k := range keys {
			a, ok := cfg.Auths[k]
			if !ok {
				continue
			}
			if a.Auth != "" {
				raw, err := base64.StdEncoding.DecodeString(a.Auth)
				if err == nil {
					if u, p, ok := strings.Cut(string(raw), ":"); ok {
						return u, p, true
					}
				}
			}
			if a.Username != "" {
				return a.Username, a.Password, true
			}
		}
		if cfg.CredsStore != "" {
			return credHelper(cfg.CredsStore, keys[0])
		}
		return "", "", false
	}
}

func credHelper(name, server string) (string, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker-credential-"+name, "get")
	cmd.Stdin = strings.NewReader(server)
	var out bytes.Buffer
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return "", "", false
	}
	var v struct{ Username, Secret string }
	if json.Unmarshal(out.Bytes(), &v) != nil || v.Secret == "" {
		return "", "", false
	}
	return v.Username, v.Secret, true
}

// Env returns credentials from ZGAP_REGISTRY_USERNAME and
// ZGAP_REGISTRY_PASSWORD for one registry, falling back to next.
func Env(only string, next Credentials) Credentials {
	return func(registry string) (string, string, bool) {
		u, p := os.Getenv("ZGAP_REGISTRY_USERNAME"), os.Getenv("ZGAP_REGISTRY_PASSWORD")
		if registry == only && (u != "" || p != "") {
			return u, p, true
		}
		if next == nil {
			return "", "", false
		}
		return next(registry)
	}
}
