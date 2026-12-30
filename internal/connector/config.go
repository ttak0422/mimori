// Package connector manages user-approved MCP servers for local parent
// conversations. A provider sees only redacted descriptors and approved tools.
package connector

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ttak0422/mimori/v2/internal/job"
	"github.com/ttak0422/mimori/v2/internal/journal"
	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/state"
)

type Scope struct{ Project, Instance, ID string }
type Config struct {
	Scope
	Command, Environment []string `json:",omitempty"`
	Directory, URL       string   `json:",omitempty"`
	// Values are environment variable names, never header values.
	Headers  map[string]string `json:",omitempty"`
	Allow    []string
	Timeout  int
	Disabled bool
}
type entry struct {
	Config
	Registration, Program, Trust string
}
type file struct {
	Version  int
	Revision int64
	Servers  []entry
}
type Info struct {
	Scope
	Transport, Endpoint, Trust  string
	Allow, Environment, Headers []string `json:",omitempty"`
	Timeout                     int
	Disabled                    bool
}
type Inventory struct {
	Revision int64
	Servers  []Info
}
type Client struct {
	before func() error
	root   string
	scope  Scope
	record entry
}

var idPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$")
var envPattern = regexp.MustCompile("^[a-zA-Z_][a-zA-Z_0-9]{0,100}$")
var toolPattern = regexp.MustCompile("^[-a-zA-Z0-9_.]{1,128}$")
var ErrChanged = errors.New("MCP connection, executable or project changed. Inspect the settings again")
var ErrDisabled = errors.New("MCP server or tool is unavailable in this scope")

func path(root string) string { return filepath.Join(root, "mcp-servers.json") }
func read(root string) (file, error) {
	var f file
	err := state.ReadJSON(path(root), &f)
	if errors.Is(err, os.ErrNotExist) {
		return file{Version: 1}, nil
	}
	if err != nil || f.Version != 1 || len(f.Servers) > 128 {
		return file{}, errors.New("invalid private MCP settings")
	}
	return f, nil
}
func (x entry) info() Info {
	v := Info{Scope: x.Scope, Trust: x.Trust, Headers: slices.Sorted(maps.Keys(x.Headers)), Environment: slices.Clone(x.Environment), Allow: slices.Clone(x.Allow), Timeout: x.Timeout, Disabled: x.Disabled}
	if len(x.Command) > 0 {
		v.Transport = "stdio"
		v.Endpoint = filepath.Base(x.Command[0])
	} else if u, err := url.Parse(x.URL); err == nil {
		v.Transport = "http"
		v.Endpoint = u.Host
	}
	return v
}
func (c Client) Info() Info { return c.record.info() }

func validate(root string, c Config) (entry, error) {
	var x entry
	if !idPattern.MatchString(c.ID) || c.Instance != "" && !idPattern.MatchString(c.Instance) || c.Project != "" && !idPattern.MatchString(c.Project) || c.Timeout < 0 || c.Timeout > 120 || len(c.Allow) == 0 || len(c.Allow) > 128 || len(c.Environment) > 32 || len(c.Headers) > 16 {
		return x, errors.New("provide a scoped ID, 1–128 allowed tool names and timeout of at most 120 seconds")
	}
	if c.Timeout == 0 {
		c.Timeout = 30
	}
	for _, name := range c.Allow {
		if !toolPattern.MatchString(name) {
			return x, errors.New("invalid tool name")
		}
	}
	reg, err := project.Read(root)
	if err != nil {
		return x, err
	}
	if c.Instance != "" {
		if _, err = reg.Instance(c.Instance); err != nil {
			return x, err
		}
	}
	if c.Project != "" {
		p, err := reg.Find(c.Project)
		if err != nil || p.Registration == "" {
			return x, errors.New("unknown project registration")
		}
		x.Registration = p.Registration
	}
	if len(c.Command) > 0 {
		if c.URL != "" || len(c.Headers) > 0 || !filepath.IsAbs(c.Directory) {
			return x, errors.New("stdio requires an absolute directory and no URL or HTTP headers")
		}
		for _, name := range c.Environment {
			if !envPattern.MatchString(name) || slices.Contains([]string{"PATH", "LANG", "PWD"}, name) {
				return x, errors.New("expected environment names without values")
			}
		}
		x.Program, err = job.Fingerprint(c.Directory, c.Command)
		if err != nil {
			return x, errors.New("invalid MCP executable or working directory")
		}
	} else {
		u, err := url.Parse(c.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(c.URL) > 2048 || u.Scheme != "https" && !(u.Scheme == "http" && slices.Contains([]string{"127.0.0.1", "::1"}, u.Hostname()) && len(c.Headers) == 0) || c.Directory != "" || len(c.Environment) > 0 {
			return x, errors.New("use a credential-free HTTPS endpoint, or a loopback HTTP endpoint without headers")
		}
		for name, variable := range c.Headers {
			canonical := http.CanonicalHeaderKey(name)
			if !envPattern.MatchString(variable) || !toolPattern.MatchString(name) || strings.IndexFunc(name, unicode.IsSpace) >= 0 || canonical != "Authorization" && !strings.HasPrefix(canonical, "X-") {
				return x, errors.New("map Authorization or X- headers to environment variable names")
			}
		}
	}
	x.Config = c
	x.Trust = journal.Hash(x)
	return x, nil
}

func Plan(root string, c Config) (Inventory, error) {
	f, err := read(root)
	if err != nil {
		return Inventory{}, err
	}
	x, err := validate(root, c)
	if err != nil {
		return Inventory{}, err
	}
	return Inventory{Revision: f.Revision, Servers: []Info{x.info()}}, nil
}
func describe(f file) Inventory {
	out := Inventory{Revision: f.Revision, Servers: []Info{}}
	for _, x := range f.Servers {
		out.Servers = append(out.Servers, x.info())
	}
	return out
}
func List(root string) (Inventory, error) {
	f, err := read(root)
	if err != nil {
		return Inventory{}, err
	}
	return describe(f), nil
}
func Change(root string, c Config, rev int64, trust string, remove bool) (Inventory, error) {
	if err := state.PrivateDir(root, true); err != nil {
		return Inventory{}, err
	}
	lock, err := state.Lock(filepath.Join(root, "mcp-servers.lock"))
	if err != nil {
		return Inventory{}, err
	}
	defer lock.Close()
	f, err := read(root)
	if err != nil {
		return Inventory{}, err
	}
	if f.Revision != rev || trust == "" {
		return Inventory{}, ErrChanged
	}
	i := slices.IndexFunc(f.Servers, func(x entry) bool { return x.Scope == c.Scope })
	if remove {
		if i < 0 || f.Servers[i].Trust != trust {
			return Inventory{}, ErrChanged
		}
		f.Servers = slices.Delete(f.Servers, i, i+1)
	} else {
		x, err := validate(root, c)
		if err != nil {
			return Inventory{}, err
		}
		if x.Trust != trust {
			return Inventory{}, ErrChanged
		}
		if i < 0 {
			if len(f.Servers) >= 128 {
				return Inventory{}, errors.New("too many MCP servers")
			}
			f.Servers = append(f.Servers, x)
		} else {
			f.Servers[i] = x
		}
	}
	f.Revision++
	if err = state.WriteJSON(path(root), f); err != nil {
		return Inventory{}, err
	}
	return describe(f), nil
}

// A project override shadows the environment even when disabled or stale.
// It never silently falls back to a differently targeted connection.
func resolve(f file, s Scope) (entry, error) {
	var selected entry
	best := -1
	for _, x := range f.Servers {
		if x.ID != s.ID || x.Project != "" && x.Project != s.Project || x.Instance != "" && x.Instance != s.Instance {
			continue
		}
		score := 0
		if x.Project != "" {
			score += 2
		}
		if x.Instance != "" {
			score++
		}
		if score > best {
			best = score
			selected = x
		}
	}
	if best < 0 || selected.Disabled {
		return entry{}, ErrDisabled
	}
	return selected, nil
}
func Effective(root string, s Scope) ([]Info, error) {
	f, err := read(root)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Info
	for _, x := range f.Servers {
		if seen[x.ID] {
			continue
		}
		seen[x.ID] = true
		s.ID = x.ID
		v, err := resolve(f, s)
		if err == nil {
			out = append(out, v.info())
		}
	}
	return out, nil
}
func Open(root string, s Scope, trust string) (Client, error) {
	f, err := read(root)
	if err != nil {
		return Client{}, err
	}
	v, err := resolve(f, s)
	if err != nil {
		return Client{}, err
	}
	if trust != "" && trust != v.Trust {
		return Client{}, ErrChanged
	}
	reg, err := project.Read(root)
	if err != nil {
		return Client{}, err
	}
	settings, err := reg.Effective(s.Project)
	if err != nil {
		return Client{}, err
	}
	if disabled(settings.Tools, v.ID) {
		return Client{}, ErrDisabled
	}
	if s.Instance != "" {
		instance, err := reg.Instance(s.Instance)
		if err != nil || instance.Disabled || disabled(instance.Tools, v.ID) {
			return Client{}, ErrDisabled
		}
	}
	checked, err := validate(root, v.Config)
	if err != nil || checked.Trust != v.Trust || v.Program != checked.Program || v.Registration != checked.Registration {
		return Client{}, ErrChanged
	}
	return Client{root: root, scope: s, record: v}, nil
}
func disabled(tools map[string]bool, id string) bool {
	v, ok := tools["mcp."+id]
	return ok && !v
}
