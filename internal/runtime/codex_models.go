package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

type codexRead func(method string, params fields, result any) error

// Explicit reads use an independent, short-lived connection. Never bind or
// resume a thread, or touch the leases of any live turns.
func withCodexReader[T any](ctx context.Context, cwd string, read func(codexRead) (T, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	var pool codexPool
	c, err := pool.acquire(cwd, "")
	if err != nil {
		return zero, err
	}
	// Close interrupts a blocked pipe even during initialization. Its sync.Once
	// also makes the caller wait until the temporary process has been reaped.
	stop := context.AfterFunc(ctx, c.proc.Close)
	defer c.proc.Close()
	defer c.release(0, false)
	defer stop()
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-c.ctx.Done():
		return zero, errors.New("Codex initialization failed")
	case <-c.ready:
	}

	return read(func(method string, params fields, result any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.request(method, method, params); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.ctx.Done():
			return errors.New("Codex disconnected during " + method)
		case f := <-c.frames:
			if f.Error != nil {
				return errors.New("Codex rejected " + method)
			}
			if json.Unmarshal(f.Result, result) != nil {
				return errors.New("invalid Codex response to " + method)
			}
			return nil
		}
	})
}

func codexModels(ctx context.Context, cwd string) ([]modelInfo, error) {
	return withCodexReader(ctx, cwd, readCodexModels)
}

func readCodexModels(read codexRead) ([]modelInfo, error) {
	models := []modelInfo{}
	seen := map[string]bool{}
	cursors := map[string]bool{}
	params := fields{}
	for {
		var page struct {
			Data []struct {
				Model                     string
				Hidden                    bool
				SupportedReasoningEfforts []struct{ ReasoningEffort string }
			}
			NextCursor string
		}
		if err := read("model/list", params, &page); err != nil {
			return nil, err
		}
		if page.Data == nil {
			return nil, errors.New("invalid Codex model list")
		}
		for _, v := range page.Data {
			if v.Hidden || seen[v.Model] {
				continue
			}
			if !validModel(v.Model) {
				return nil, errors.New("invalid Codex model name")
			}
			seen[v.Model] = true
			info := modelInfo{Model: v.Model}
			for _, option := range v.SupportedReasoningEfforts {
				info.Efforts = append(info.Efforts, option.ReasoningEffort)
			}
			models = append(models, info)
		}
		if page.NextCursor == "" {
			return models, nil
		}
		if cursors[page.NextCursor] {
			return nil, errors.New("repeated Codex model list cursor")
		}
		cursors[page.NextCursor] = true
		params["cursor"] = page.NextCursor
	}
}
