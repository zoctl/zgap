package sshtarget

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// hostConfig is the part of ssh_config zgap uses.
type hostConfig struct {
	HostName, User, Port string
	IdentityFiles        []string
}

// readSSHConfig applies Host blocks matching host from an ssh_config file:
// first value wins, IdentityFile accumulates. Match blocks and Include are
// skipped.
func readSSHConfig(file, host, home string) hostConfig {
	var hc hostConfig
	f, err := os.Open(file)
	if err != nil {
		return hc
	}
	defer f.Close()
	active := true
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val := splitConfigLine(line)
		switch key {
		case "host":
			active = hostMatches(strings.Fields(val), host)
			continue
		case "match":
			active = false
			continue
		}
		if !active {
			continue
		}
		val = strings.Trim(val, `"`)
		switch key {
		case "hostname":
			if hc.HostName == "" {
				hc.HostName = strings.ReplaceAll(val, "%h", host)
			}
		case "user":
			if hc.User == "" {
				hc.User = val
			}
		case "port":
			if hc.Port == "" {
				hc.Port = val
			}
		case "identityfile":
			p := strings.ReplaceAll(val, "%d", home)
			if p == "~" || strings.HasPrefix(p, "~/") {
				p = filepath.Join(home, strings.TrimPrefix(p, "~"))
			}
			hc.IdentityFiles = append(hc.IdentityFiles, p)
		}
	}
	return hc
}

func splitConfigLine(line string) (string, string) {
	i := strings.IndexAny(line, " \t=")
	if i < 0 {
		return strings.ToLower(line), ""
	}
	key := strings.ToLower(line[:i])
	val := strings.TrimLeft(line[i:], " \t")
	val = strings.TrimPrefix(val, "=")
	return key, strings.TrimSpace(val)
}

// hostMatches applies ssh_config Host patterns: any positive match wins
// unless a negated pattern matches.
func hostMatches(patterns []string, host string) bool {
	host = strings.ToLower(host)
	ok := false
	for _, p := range patterns {
		p = strings.ToLower(p)
		neg := strings.HasPrefix(p, "!")
		p = strings.TrimPrefix(p, "!")
		if m, _ := path.Match(p, host); m {
			if neg {
				return false
			}
			ok = true
		}
	}
	return ok
}
