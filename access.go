package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	maxFiles   = 128
	maxEntries = 32768
	maxDepth   = 32
)

var errScope = errors.New("no accessible files under the configured MCP policy")

var errCredential = errors.New("MCP input matches a protected content pattern; provide a sanitized copy")

// Apply before parsing or SQL projection. This is a guard for recognizable
// credentials, not a classifier for arbitrary sensitive business data.
var credential = regexp.MustCompile(`(?i)-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----|\b(?:proxy-)?authorization["']?\s*:\s*["']?(?:basic|bearer)\s+\S+|\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|password|client[_-]?secret|private[_-]?key)["']?\s*[:=]\s*["']?[^\s"',;}]{4,}`)

type contentPolicy []*regexp.Regexp

func (p *contentPolicy) add(expr string) error {
	if len(expr) == 0 || len(expr) > 4096 || len(*p) >= 16 {
		return errors.New("use up to 16 nonempty content patterns of at most 4096 bytes each")
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return errors.New("invalid protected content pattern")
	}
	*p = append(*p, re)
	return nil
}

func (p contentPolicy) blocked(data []byte) bool {
	for _, re := range p {
		if re.Match(data) {
			return true
		}
	}
	return false
}

func (p contentPolicy) check(samples ...string) error {
	for _, sample := range samples {
		for _, re := range p {
			if re.MatchString(sample) {
				return errCredential
			}
		}
	}
	return nil
}

// Match slash-separated components identically on all three systems. The
// optional operator allowlist can only narrow the server's built-in policy.
type filePolicy []string

func validPattern(pattern string) bool {
	if !fs.ValidPath(pattern) || pattern == "." || !filepath.IsLocal(pattern) ||
		strings.ContainsAny(pattern, ":\x00\\") || strings.Count(pattern, "/") >= maxDepth {
		return false
	}
	for part := range strings.SplitSeq(pattern, "/") {
		if _, err := path.Match(part, ""); err != nil {
			return false
		}
	}
	return true
}

func (p *filePolicy) add(pattern string) error {
	pattern = filepath.ToSlash(pattern)
	if !validPattern(pattern) || len(*p) >= maxFiles {
		return errors.New("use a relative MCP file pattern with at most 32 components")
	}
	*p = append(*p, pattern)
	return nil
}

func restrictedPart(name string) bool {
	if name == "" || name[0] == '.' || strings.TrimSpace(name) != name ||
		strings.HasSuffix(name, ".") || strings.ContainsAny(name, ":\\") ||
		windowsACL && strings.Contains(name, "~") {
		return true
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return true
		}
	}
	n := strings.ToLower(name)
	switch n {
	case keyFolder, stateKeyFile, "kubeconfig", "netrc", "_netrc", "authorized_keys",
		"known_hosts", "shadow", "passwd", "auth.json", "application_default_credentials.json":
		return true
	}
	for _, prefix := range []string{"id_rsa", "id_dsa", "id_ed25519", "id_ecdsa", "state.sqlite3"} {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	for word := range strings.FieldsFuncSeq(n, func(r rune) bool {
		return r == '.' || r == '-' || r == '_' || r == ' '
	}) {
		switch word {
		case "env", "credentials", "credential", "secrets", "secret", "passwords", "password", "tokens",
			"key", "pem", "p12", "pfx", "ppk", "jks", "keystore", "keychain", "kdbx", "keytab", "tfstate":
			return true
		}
	}
	return false
}

func (p filePolicy) permits(name string) bool {
	name = filepath.ToSlash(name)
	if !fs.ValidPath(name) || name == "." || privatePath(name) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if restrictedPart(part) {
			return false
		}
	}
	if len(p) == 0 {
		return true
	}
	for _, pattern := range p {
		if ok, _ := path.Match(pattern, name); ok {
			return true
		}
	}
	return false
}

// Walk only matching real directories. A glob must not expose restricted
// names in results or diagnostics, or follow links while discovering files.
func (s *store) scopedPaths(patterns []string) ([]string, error) {
	if len(patterns) > maxFiles {
		return nil, errors.New("too many MCP paths")
	}
	budget := maxEntries
	var names []string
	var walk func(string, []string) error
	walk = func(base string, parts []string) error {
		pattern := parts[0]
		visit := func(part string) error {
			budget--
			if budget < 0 {
				return errors.New("MCP directory scan limit exceeded")
			}
			if restrictedPart(part) {
				return nil
			}
			name := path.Join(base, part)
			if len(parts) == 1 && !s.policy.permits(name) {
				return nil
			}
			fi, e := s.root.Lstat(filepath.FromSlash(name))
			if errors.Is(e, os.ErrNotExist) {
				return nil
			}
			if e != nil {
				return errScope
			}
			if linkedPath(fi) {
				return nil
			}
			if len(parts) > 1 {
				if fi.IsDir() {
					return walk(name, parts[1:])
				}
				return nil
			}
			if fi.Mode().IsRegular() {
				if len(names) >= maxFiles {
					return errors.New("too many MCP input files")
				}
				names = append(names, name)
			}
			return nil
		}
		if !strings.ContainsAny(pattern, "*?[") {
			return visit(pattern)
		}
		dir, err := s.root.Open(filepath.FromSlash(base))
		if err != nil {
			return errScope
		}
		defer dir.Close()
		for {
			entries, err := dir.ReadDir(128)
			for _, ent := range entries {
				if ok, _ := path.Match(pattern, ent.Name()); ok {
					if e := visit(ent.Name()); e != nil {
						return e
					}
				} else {
					budget--
					if budget < 0 {
						return errors.New("MCP directory scan limit exceeded")
					}
				}
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return errScope
			}
		}
	}
	for _, pattern := range patterns {
		p := filepath.ToSlash(pattern)
		if !validPattern(p) {
			return nil, errScope
		}
		prev := len(names)
		if err := walk(".", strings.Split(p, "/")); err != nil {
			return nil, err
		}
		if len(names) == prev {
			return nil, errScope
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
