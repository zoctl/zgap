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
				hc.HostName = expandTokens(val, map[byte]string{'h': host})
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
			// Expanded by identityFile once the user is known: a later
			// block can still set it.
			hc.IdentityFiles = append(hc.IdentityFiles, val)
		}
	}
	return hc
}

// identityFile expands an IdentityFile the way ssh does: ~ and %d are the
// local home, %h the remote host name, %n the host as given, %r the remote
// user, %u the local user, %% a percent sign.
func identityFile(p, home, hostName, alias, remoteUser, localUser string) string {
	p = expandTokens(p, map[byte]string{'d': home, 'h': hostName, 'n': alias, 'r': remoteUser, 'u': localUser})
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return p
}

// expandTokens replaces %x for each x in vals and %% with %, in one pass so
// a value holding % is left alone. Unknown tokens stay as they are.
func expandTokens(s string, vals map[byte]string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		c := s[i+1]
		if v, ok := vals[c]; ok {
			b.WriteString(v)
		} else if c == '%' {
			b.WriteByte('%')
		} else {
			b.WriteString(s[i : i+2])
		}
		i++
	}
	return b.String()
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
