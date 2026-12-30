package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ttak0422/mimori/v2/internal/access"
	"github.com/ttak0422/mimori/v2/internal/artifact"
	"github.com/ttak0422/mimori/v2/internal/orchestration"
	"github.com/ttak0422/mimori/v2/internal/project"
	"github.com/ttak0422/mimori/v2/internal/state"
)

const ProtocolVersion = 2

type Policy struct {
	Providers                                                      []string
	Models                                                         map[string][]string
	PlanOnly, DisableDelegation, DisableHistory, DisableAutomation bool
	Depth, Parallel, Total, Seconds, Tokens                        int
}

type TargetInfo struct {
	RetryAt            int64 `json:",omitempty"`
	Instance, Provider string
	Models             []string `json:",omitempty"`
	Unavailable        string   `json:",omitempty"`
}
type Capability struct {
	Instances                                             []TargetInfo     `json:",omitempty"`
	Defaults                                              project.Settings `json:",omitempty"`
	Provider, Environment, Project, Instance, Unavailable string
	Features, Models, Access, Interaction                 []string
	Efforts                                               map[string][]string
	Limits                                                Policy
	RetryAt                                               int64
}

func PolicyAt(root string) (Policy, error) {
	p := Policy{Depth: maxDepth, Parallel: 8, Total: 64, Seconds: 3600, Tokens: 1000000}
	file := filepath.Join(root, "policy.json")
	if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err := state.ReadJSON(file, &p); err != nil {
		return p, errors.New("cannot read valid private policy.json")
	}
	if p.Depth < 1 || p.Depth > maxDepth || p.Parallel < 1 || p.Parallel > orchestration.MaxSiblings || p.Total < 1 || p.Total > 4096 || p.Seconds < 1 || p.Seconds > 86400 || p.Tokens < 1 {
		return p, errors.New("invalid policy limits")
	}
	return p, nil
}
func (p Policy) check(driver string, s Summary, history bool) error {
	if p.Providers != nil && !slices.Contains(p.Providers, driver) {
		return errors.New("provider disabled by policy")
	}
	if allow, set := p.Models[driver]; set && (s.Model == "" || !slices.Contains(allow, s.Model)) {
		return errors.New("explicit permitted model required by policy")
	}
	if p.PlanOnly && !s.Plan || p.DisableHistory && history {
		return errors.New("mode or retention denied by policy")
	}
	if s.TaskID != "" && (p.DisableDelegation || s.Depth > p.Depth) {
		return errors.New("delegation disabled by policy")
	}
	return nil
}

func (m *manager) authorize(s Summary, history bool) (Policy, error) {
	p, err := PolicyAt(m.stateRoot())
	if err != nil {
		return p, err
	}
	target := m.provider
	if s.Driver != "" {
		target = s.Driver
	}
	if s.ExternalGrant != "" {
		if err = access.Bound(context.Background(), m.stateRoot(), s.ExternalGrant, target, s.Project, s.Plan, s.Reviews, history); err != nil {
			return p, err
		}
	}
	if err = p.check(target, s, history); err != nil {
		return p, err
	}
	reg, err := project.Read(m.stateRoot())
	if err != nil {
		return p, err
	}
	if s.Registration != "" {
		p0, err := reg.Find(s.Project)
		if err != nil || p0.Registration != s.Registration {
			return p, errors.New("project was unregistered or its workspace set changed")
		}
	}
	if err = reg.Check(s.Project, s.Instance, target, s.Model, ""); err != nil {
		return p, err
	}
	if until := m.retryAt[providerKey(target, s.Instance)]; until > time.Now().UnixMilli() {
		return p, fmt.Errorf("provider paused until %s; use resume-provider after verifying availability", time.UnixMilli(until).UTC().Format(time.RFC3339))
	}
	return p, nil
}

// The default instance retains the v2 driver key. Named instances have
// independent retry windows even if they use the same underlying adapter.
func providerKey(provider, instance string) string {
	if instance == "" || instance == provider {
		return provider
	}
	return provider + "/" + instance
}
func (m *manager) recordLimit(r *run, err error) {
	if err == nil {
		return
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "rate limit") && !strings.Contains(msg, "quota exceeded") && !strings.Contains(msg, "usage limit") {
		return
	}
	if m.retryAt == nil {
		m.retryAt = map[string]int64{}
	}
	m.retryAt[providerKey(r.driver(), r.s.Instance)] = time.Now().Add(time.Minute).UnixMilli()
}

func (m *manager) capabilities(q Request) Response {
	p, err := PolicyAt(m.stateRoot())
	if err != nil {
		return Response{Error: err.Error()}
	}
	reg, err := project.Read(m.stateRoot())
	if err != nil {
		return Response{Error: err.Error()}
	}
	conf, err := reg.Effective(q.Project)
	if err != nil {
		return Response{Error: err.Error()}
	}
	env := digest(m.stateRoot())[:32]
	if d, e := access.Identity(context.Background(), m.stateRoot()); e == nil {
		env = d.ID
	}
	instance := q.Instance
	if instance == "" {
		instance = q.Provider
	}
	c := Capability{Defaults: conf, Provider: q.Provider, Instance: instance, Environment: env, Project: q.Project, Limits: p, RetryAt: m.retryAt[providerKey(q.Provider, instance)],
		Access: []string{"approval-required", "read-only"}, Interaction: []string{"default", "plan"},
		Features: []string{"list", "read", "wait", "answer", "stop", "resume", "queue"}}
	if p.PlanOnly {
		c.Interaction = []string{"plan"}
	}
	for _, inst := range reg.Instances {
		if inst.Provider != q.Provider {
			continue
		}
		offer := TargetInfo{Instance: inst.ID, Provider: inst.Provider, Models: inst.Models, RetryAt: m.retryAt[providerKey(inst.Provider, inst.ID)]}
		if offer.RetryAt > time.Now().UnixMilli() {
			offer.Unavailable = "provider instance paused until " + time.UnixMilli(offer.RetryAt).UTC().Format(time.RFC3339)
		}
		if inst.Disabled {
			offer.Unavailable = "instance disabled"
		}
		if subset, ok := p.Models[inst.Provider]; ok {
			if inst.Models == nil {
				offer.Models = slices.Clone(subset)
			} else {
				offer.Models = slices.DeleteFunc(slices.Clone(inst.Models), func(m string) bool { return !slices.Contains(subset, m) })
			}
		}
		if offer.Models != nil && len(offer.Models) == 0 {
			offer.Unavailable = "no permitted models"
		}
		c.Instances = append(c.Instances, offer)
	}
	if q.Provider != "codex" && q.Provider != "claude-code" {
		c.Unavailable = "legacy sessions can only resume"
	} else if p.Providers != nil && !slices.Contains(p.Providers, q.Provider) {
		c.Unavailable = "provider disabled by policy"
	} else if !slices.ContainsFunc(c.Instances, func(t TargetInfo) bool { return t.Instance == c.Instance && t.Unavailable == "" }) {
		c.Unavailable = "provider instance unavailable"
	} else if _, err := Call(Request{Op: "probe", Provider: q.Provider, Cwd: q.Cwd}); err != nil {
		c.Unavailable = err.Error()
	} else {
		c.Features = append(c.Features, "launch", "steer", "output", "configure", "branch", "worktree", "attachments")
		if artifact.Available() {
			c.Features = append(c.Features, "html")
		}
		if !p.DisableDelegation {
			c.Features = append(c.Features, "delegate", "review", "question")
		}
	}
	return Response{Protocol: ProtocolVersion, Capabilities: &c}
}

func (c *Capability) discover(cwd string) {
	if c.Unavailable != "" {
		return
	}
	models, err := listModels(c.Provider, cwd)
	if err != nil {
		c.Unavailable = err.Error()
		return
	}
	c.Efforts = map[string][]string{}
	for i, t := range c.Instances {
		if t.Unavailable != "" {
			continue
		}
		allowed := []string{}
		for _, id := range models.Models {
			if t.Models == nil || slices.Contains(t.Models, id) {
				allowed = append(allowed, id)
				if t.Instance == c.Instance {
					c.Efforts[id] = models.Efforts[id]
				}
			}
		}
		c.Instances[i].Models = allowed
		if t.Instance == c.Instance {
			c.Models = allowed
		}
		if len(allowed) == 0 {
			c.Instances[i].Unavailable = "no advertised models permitted"
			if t.Instance == c.Instance {
				c.Unavailable = c.Instances[i].Unavailable
			}
		}
	}
}
func checkExplicitModel(driver, cwd, model, effort string) error {
	if model == "" {
		return nil
	}
	res, err := listModels(driver, cwd)
	if err != nil {
		return err
	}
	if !slices.Contains(res.Models, model) {
		return errors.New("model is not advertised by the target")
	}
	if effort != "" && !slices.Contains(res.Efforts[model], effort) {
		return errors.New("effort is not advertised for this model")
	}
	return nil
}
