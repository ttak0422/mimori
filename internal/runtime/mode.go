package runtime

import "errors"

func (q Request) planChoice(s Summary) (bool, error) {
	if q.PreviousPlan != nil && *q.PreviousPlan != s.Plan {
		return false, errors.New("thread mode changed in another editor; refresh and confirm the mode")
	}
	if q.Plan == nil {
		if q.Op == "send-mode" || q.Op == "btw-mode" {
			return false, errors.New("plan setting required")
		}
		return s.Plan, nil
	}
	if q.Provider != "codex" && q.Provider != "claude-code" {
		return false, errors.New("legacy threads do not support plan mode")
	}
	return *q.Plan, nil
}
