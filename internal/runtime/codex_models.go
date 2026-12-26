package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// An explicit picker request gets a short-lived, independent connection.
// Never touch the leases, turns or environment of a running thread.
func codexModels(ctx context.Context, cwd string) ([]modelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var pool codexPool
	c, err := pool.acquire(cwd, "")
	if err != nil {
		return nil, err
	}
	// Close interrupts a blocked pipe even during initialization. Its sync.Once
	// also makes the caller wait until the temporary process has been reaped.
	stop := context.AfterFunc(ctx, c.proc.Close)
	defer c.proc.Close()
	defer c.release(0, false)
	defer stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.ctx.Done():
		return nil, errors.New("Codex initialization failed")
	case <-c.ready:
	}

	models := []modelInfo{}
	seen := map[string]bool{}
	cursors := map[string]bool{}
	params := fields{}
	for {
		if err := c.request("models", "model/list", params); err != nil {
			return nil, err
		}
		var page struct {
			Data []struct {
				Model                     string
				Hidden                    bool
				SupportedReasoningEfforts []struct{ ReasoningEffort string }
			}
			NextCursor string
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.ctx.Done():
			return nil, errors.New("Codex disconnected while listing models")
		case f := <-c.frames:
			if f.Error != nil {
				return nil, errors.New("Codex rejected model/list")
			}
			if json.Unmarshal(f.Result, &page) != nil || page.Data == nil {
				return nil, errors.New("invalid Codex model list")
			}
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
