package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func validModel(model string) bool {
	return model != "" && len(model) <= 256 && model[0] != '-' && utf8.ValidString(model) &&
		strings.IndexFunc(model, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

type modelInfo struct {
	Model   string
	Efforts []string
}

// Codex publishes effort IDs dynamically. Claude's SDK takes a closed enum.
var effortID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func validEffort(provider, effort string) bool {
	switch provider {
	case "codex":
		return effortID.MatchString(effort)
	case "claude-code":
		return slices.Contains([]string{"low", "medium", "high", "xhigh", "max"}, effort)
	}
	return false
}

func (q Request) modelChoice(s Summary) (string, string, error) {
	if q.PreviousModel != nil && *q.PreviousModel != s.Model || q.PreviousEffort != nil && *q.PreviousEffort != s.Effort {
		return "", "", errors.New("thread model or effort changed in another editor; refresh and reopen the draft")
	}
	if q.Model == nil && q.Effort == nil {
		return s.Model, s.Effort, nil
	}
	if q.Provider != "codex" && q.Provider != "claude-code" {
		return "", "", errors.New("legacy threads do not support model overrides")
	}
	model, effort := s.Model, s.Effort
	if q.Model != nil {
		model = *q.Model
		if model != "" && !validModel(model) {
			return "", "", errors.New("invalid model ID")
		}
		if model == "" && s.Model != "" {
			return "", "", errors.New("choose a model or start a new thread for the harness default")
		}
		if model != s.Model {
			effort = ""
		}
	}
	if q.Effort != nil {
		effort = *q.Effort
	}
	if effort != "" && (model == "" || !validEffort(q.Provider, effort)) {
		return "", "", errors.New("invalid effort or missing model ID")
	}
	// Omitting effort on a warm or resumed Codex thread keeps the old value.
	if q.Provider == "codex" && s.Effort != "" && effort == "" {
		return "", "", errors.New("choose an explicit effort or start a new thread for the Codex default")
	}
	return model, effort, nil
}

// Keep the harness-reported model separate from the requested ID. An alias
// may resolve differently on a later launch. Never turn it into an override.
func (r *run) observedModel(model string) {
	if !validModel(model) {
		return
	}
	r.Lock()
	defer r.Unlock()
	if r.s.active == r {
		r.s.ActualModel = model
	}
}

// Model discovery is explicit, bounded and independent of conversation state.
// It neither starts a daemon nor sends a user message.
func listModels(provider, cwd string) (Response, error) {
	if !filepath.IsAbs(cwd) {
		return Response{}, errors.New("absolute working directory required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var models []modelInfo
	var err error
	switch provider {
	case "codex":
		models, err = codexModels(ctx, cwd)
	case "claude-code":
		if node == "" || bridge == "" {
			return Response{}, errors.New("this build does not include the Claude SDK")
		}
		cli, lookupErr := claudeCLI()
		if lookupErr != nil {
			return Response{}, lookupErr
		}
		cmd := exec.CommandContext(ctx, node, filepath.Join(filepath.Dir(bridge), "models.js"), cli)
		cmd.Dir = cwd
		cmd.WaitDelay = 250 * time.Millisecond
		out, runErr := cmd.Output()
		if runErr != nil || json.Unmarshal(out, &models) != nil {
			err = errors.New("Claude Code model discovery failed")
		}
	default:
		return Response{}, errors.New("this harness does not support model selection")
	}
	if ctx.Err() != nil {
		return Response{}, errors.New("model discovery timed out")
	}
	if err != nil {
		return Response{}, err
	}
	result := Response{Efforts: make(map[string][]string)}
	for _, info := range models {
		if !validModel(info.Model) {
			continue
		}
		result.Models = append(result.Models, info.Model)
		for _, level := range info.Efforts {
			if validEffort(provider, level) && !slices.Contains(result.Efforts[info.Model], level) {
				result.Efforts[info.Model] = append(result.Efforts[info.Model], level)
			}
		}
	}
	if len(result.Models) == 0 {
		return Response{}, errors.New("harness returned no available models")
	}
	return result, nil
}
