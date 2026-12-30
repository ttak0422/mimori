// Package project owns project registration and options within an
// environment. Removing a registration never removes a checkout.
package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ttak0422/mimori/v2/internal/state"
	"github.com/ttak0422/mimori/v2/internal/workspace"
)

type Settings struct {
	Target, Instance, Model, Effort *string         `json:",omitempty"`
	Plan, Reviews                   *bool           `json:",omitempty"`
	Tools                           map[string]bool `json:",omitempty"`
}

type Instance struct {
	ID, Provider string
	Disabled     bool
	Models       []string
	Tools        map[string]bool `json:",omitempty"`
}

type Repository struct {
	Location workspace.Location
	Origin   string
}
type Folder struct{ Path, Identity string }
type Project struct {
	Folders      []Folder `json:",omitempty"`
	Registration string   `json:",omitempty"`
	ID, Name     string
	Repositories []Repository
	Settings     Settings
	Updated      int64
}
type Registry struct {
	Version   int
	Revision  int64
	Defaults  Settings
	Projects  []Project
	Instances []Instance
}
type Request struct {
	Folders                       []string
	ResetSettings                 bool
	ID, Name, Source, Destination string
	Paths                         []string
	Settings                      Settings
	Instance                      Instance
	Revision                      int64
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$`)

func (v Settings) validate() error {
	if v.Target != nil && *v.Target != "" && *v.Target != "codex" && *v.Target != "claude-code" {
		return errors.New("unknown provider")
	}
	for _, p := range []*string{v.Model, v.Effort, v.Instance} {
		if p != nil && (len(*p) > 256 || strings.IndexFunc(*p, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0) {
			return errors.New("invalid instance, model or effort")
		}
	}
	if v.Instance != nil && *v.Instance != "" && !identifier.MatchString(*v.Instance) || v.Model != nil && strings.HasPrefix(*v.Model, "-") {
		return errors.New("invalid instance or model ID")
	}
	for k := range v.Tools {
		if !identifier.MatchString(k) {
			return errors.New("invalid tool ID")
		}
	}
	return nil
}

func (v Instance) validate() error {
	if !identifier.MatchString(v.ID) || v.Provider != "codex" && v.Provider != "claude-code" || v.ID == "codex" && v.Provider != "codex" || v.ID == "claude-code" && v.Provider != "claude-code" {
		return errors.New("invalid provider instance")
	}
	seen := make(map[string]bool)
	for _, model := range v.Models {
		if model == "" || seen[model] || (Settings{Model: &model}).validate() != nil {
			return errors.New("invalid or duplicate instance model")
		}
		seen[model] = true
	}
	return (Settings{Tools: v.Tools}).validate()
}

func Read(root string) (Registry, error) {
	var r Registry
	path := filepath.Join(root, "projects.json")
	_, err := os.Lstat(path)
	if err == nil {
		err = state.ReadJSON(path, &r)
		if err != nil {
			return Registry{}, errors.New("unreadable project registry")
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return Registry{Version: 1, Projects: []Project{}, Instances: []Instance{{ID: "codex", Provider: "codex"}, {ID: "claude-code", Provider: "claude-code"}}}, nil
	}
	if err != nil || r.Version != 1 || r.Revision < 0 || r.Defaults.validate() != nil {
		return Registry{}, errors.New("unreadable project registry or incompatible format")
	}
	instances := map[string]bool{}
	for _, v := range r.Instances {
		if v.validate() != nil || instances[v.ID] {
			return Registry{}, errors.New("invalid or duplicate provider instance")
		}
		instances[v.ID] = true
	}
	projects := map[string]bool{}
	for _, p := range r.Projects {
		if !identifier.MatchString(p.ID) || projects[p.ID] || p.Settings.validate() != nil || len(p.Name) > 256 || strings.IndexFunc(p.Name, unicode.IsControl) >= 0 {
			return Registry{}, errors.New("invalid or duplicate project")
		}
		projects[p.ID] = true
	}
	return r, nil
}
func (r Registry) Find(id string) (Project, error) {
	for _, p := range r.Projects {
		if p.ID == id {
			return p, nil
		}
	}
	return Project{}, errors.New("unknown or unregistered project")
}
func (r Registry) Instance(id string) (Instance, error) {
	for _, p := range r.Instances {
		if p.ID == id {
			return p, nil
		}
	}
	return Instance{}, errors.New("unknown provider instance")
}

// Merge scalar overrides independently, including explicit empty values.
// A disabled tool cannot be re-enabled at a narrower scope.
func (r Registry) Effective(id string) (Settings, error) {
	d := r.Defaults
	merged := map[string]bool{}
	for k, v := range d.Tools {
		merged[k] = v
	}
	d.Tools = merged
	if id == "" {
		return d, nil
	}
	p, err := r.Find(id)
	if err != nil {
		return d, err
	}
	o := p.Settings
	if o.Target != nil {
		d.Target = o.Target
		d.Instance = nil
		d.Model = nil
		d.Effort = nil
	}
	if o.Instance != nil {
		d.Instance = o.Instance
	}
	if o.Model != nil {
		d.Model = o.Model
		d.Effort = nil
	}
	if o.Effort != nil {
		d.Effort = o.Effort
	}
	if o.Plan != nil {
		d.Plan = o.Plan
	}
	if o.Reviews != nil {
		d.Reviews = o.Reviews
	}
	for k, v := range o.Tools {
		if allowed, ok := d.Tools[k]; !ok || allowed {
			d.Tools[k] = v
		}
	}
	return d, nil
}
func (r Registry) Check(id, instance, driver, model, tool string) error {
	conf, err := r.Effective(id)
	if err != nil {
		return err
	}
	if instance == "" {
		instance = driver
	}
	if driver == "bedrock" || driver == "claude" {
		if instance == driver && tool == "" {
			return nil
		}
	}
	selected, err := r.Instance(instance)
	if err != nil || selected.Provider != driver || selected.Disabled {
		return errors.New("provider instance disabled or mismatched")
	}
	if selected.Models != nil && !slices.Contains(selected.Models, model) {
		return errors.New("model unavailable on this instance")
	}
	for _, access := range []map[string]bool{conf.Tools, selected.Tools} {
		if v, ok := access[tool]; ok && !v {
			return errors.New("tool disabled by environment, project or instance")
		}
	}
	return nil
}

func (p Project) Repository(ctx context.Context, path string) (Repository, error) {
	if path == "" && len(p.Repositories) == 1 {
		path = p.Repositories[0].Location.Path
	}
	if path == "" {
		return Repository{}, errors.New("select a project repository explicitly")
	}
	current, err := workspace.Inspect(ctx, path)
	if err != nil {
		return Repository{}, err
	}
	for _, repo := range p.Repositories {
		if repo.Location.Repository != current.Repository {
			continue
		}
		if repo.Location.Common != current.Common || repo.Location.Path == current.Path && repo.Location.Identity != current.Identity {
			return Repository{}, errors.New("registered repository was replaced")
		}
		return Repository{Location: current, Origin: repo.Origin}, nil
	}
	return Repository{}, errors.New("checkout is not part of this project")
}
func (p Project) DefaultPath() string {
	if len(p.Repositories)+len(p.Folders) != 1 {
		return ""
	}
	if len(p.Repositories) == 1 {
		return p.Repositories[0].Location.Path
	}
	return p.Folders[0].Path
}
func (p Project) LocalFolder(path string) (Folder, bool) {
	for _, x := range p.Folders {
		if x.Path == path {
			return x, true
		}
	}
	return Folder{}, false
}
func Change(ctx context.Context, root, action string, q Request) (Registry, error) {
	if err := q.Settings.validate(); err != nil {
		return Registry{}, err
	}
	var next Project
	if action == "create" {
		if !identifier.MatchString(q.ID) || len(q.Paths) != 1 || len(q.Folders) != 0 || !filepath.IsAbs(q.Paths[0]) {
			return Registry{}, errors.New("use a project ID and a new absolute folder")
		}
		if len(q.Name) > 256 || strings.IndexFunc(q.Name, unicode.IsControl) >= 0 {
			return Registry{}, errors.New("invalid name")
		}
	}
	paths := len(q.Paths) + len(q.Folders)
	if action == "add" || action == "update" && paths > 0 {
		if !identifier.MatchString(q.ID) {
			return Registry{}, errors.New("project ID must be a slug")
		}
		if action == "add" && q.Name == "" {
			q.Name = q.ID
		}
		if len(q.Name) > 256 || strings.IndexFunc(q.Name, unicode.IsControl) >= 0 {
			return Registry{}, errors.New("invalid project name")
		}
		if paths < 1 || paths > 64 {
			return Registry{}, errors.New("register 1–64 repositories or folders")
		}
		next = Project{Registration: workspace.NewID(), ID: q.ID, Name: q.Name, Settings: q.Settings, Updated: time.Now().UnixMilli()}
		seen := map[string]bool{}
		for _, dir := range q.Folders {
			f, err := workspace.Folder(dir)
			if err != nil {
				return Registry{}, err
			}
			if seen[f.Identity] {
				return Registry{}, errors.New("duplicate folder")
			}
			seen[f.Identity] = true
			next.Folders = append(next.Folders, Folder{Path: f.Path, Identity: f.Identity})
		}
		for _, path := range q.Paths {
			l, err := workspace.Inspect(ctx, path)
			if err != nil {
				return Registry{}, err
			}
			if seen[l.Repository] || seen[l.Identity] {
				return Registry{}, errors.New("duplicate repository")
			}
			seen[l.Repository] = true
			next.Repositories = append(next.Repositories, Repository{Location: l, Origin: workspace.Origin(ctx, l.Path)})
		}
	}
	if err := state.PrivateDir(root, true); err != nil {
		return Registry{}, err
	}
	lock, err := state.Lock(filepath.Join(root, "projects.lock"))
	if err != nil {
		return Registry{}, err
	}
	defer lock.Close()
	r, err := Read(root)
	if err != nil {
		return r, err
	}
	if q.Revision != 0 && q.Revision != r.Revision {
		return r, errors.New("registry changed")
	}
	idx := slices.IndexFunc(r.Projects, func(p Project) bool { return p.ID == q.ID })
	switch action {
	case "create", "add":
		if idx != -1 {
			return r, errors.New("project already registered")
		}
		if action == "create" {
			// Never allocate a user-visible folder before taking the
			// registration lock and checking the requested revision.
			if err := ctx.Err(); err != nil {
				return r, err
			}
			if err := os.Mkdir(q.Paths[0], 0700); err != nil {
				return r, err
			}
			f, err := workspace.Folder(q.Paths[0])
			if err != nil {
				return r, err
			}
			if q.Name == "" {
				q.Name = q.ID
			}
			next = Project{Registration: workspace.NewID(), ID: q.ID, Name: q.Name, Settings: q.Settings, Updated: time.Now().UnixMilli(), Folders: []Folder{{Path: f.Path, Identity: f.Identity}}}
		}
		r.Projects = append(r.Projects, next)
	case "update", "unregister":
		if idx < 0 {
			return r, errors.New("unknown project")
		}
		if action == "unregister" {
			r.Projects = slices.Delete(r.Projects, idx, idx+1)
			break
		}
		if paths > 0 {
			r.Projects[idx].Repositories = next.Repositories
			r.Projects[idx].Folders = next.Folders
			r.Projects[idx].Registration = next.Registration
		}
		if q.ResetSettings || q.Settings.Target != nil || q.Settings.Instance != nil || q.Settings.Model != nil || q.Settings.Effort != nil || q.Settings.Tools != nil || q.Settings.Plan != nil || q.Settings.Reviews != nil {
			r.Projects[idx].Settings = q.Settings
		}
		if q.Name != "" {
			if len(q.Name) > 256 || strings.IndexFunc(q.Name, unicode.IsControl) >= 0 {
				return r, errors.New("invalid name")
			}
			r.Projects[idx].Name = q.Name
		}
		r.Projects[idx].Updated = time.Now().UnixMilli()
	case "defaults":
		r.Defaults = q.Settings
	case "instance":
		v := q.Instance
		if err := v.validate(); err != nil {
			return r, err
		}
		i := slices.IndexFunc(r.Instances, func(p Instance) bool { return p.ID == v.ID })
		if i == -1 {
			r.Instances = append(r.Instances, v)
		} else {
			r.Instances[i] = v
		}
	default:
		return r, errors.New("unknown project action")
	}
	r.Revision++
	return r, state.WriteJSON(filepath.Join(root, "projects.json"), r)
}
