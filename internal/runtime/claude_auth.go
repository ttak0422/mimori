package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func claudeCLI() (string, error) {
	binary, err := exec.LookPath("claude")
	if err != nil || !filepath.IsAbs(binary) {
		return "", errors.New("claude is not on PATH")
	}
	return binary, nil
}

// New threads use the local Claude Code installation. The two older
// providers keep their original account boundaries for resume only.
func (r *run) claudeEnvironment() (environment []string, binary, model string, err error) {
	switch r.provider {
	case "claude-code":
		binary, err = claudeCLI()
		// A nil Cmd.Env inherits the daemon's environment. Claude Code owns
		// account, backend and model selection. Do not serialize credentials.
		return nil, binary, "", err
	case "bedrock":
		model = os.Getenv("MIMORI_BEDROCK_MODEL")
		if model == "" || os.Getenv("AWS_REGION") == "" {
			return nil, "", "", errors.New("Bedrock needs MIMORI_BEDROCK_MODEL and AWS_REGION")
		}
		environment = env("PATH", "HOME", "AWS_REGION", "AWS_PROFILE", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
			"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK",
			"AWS_EC2_METADATA_DISABLED", "AWS_MAX_ATTEMPTS", "AWS_ENDPOINT_URL_BEDROCK",
			"ANTHROPIC_BEDROCK_BASE_URL", "CLAUDE_CODE_MAX_RETRIES")
		environment = append(environment, "CLAUDE_CONFIG_DIR="+filepath.Join(filepath.Dir(r.file), "claude"))
		return environment, "", model, nil
	case "claude":
		binary, err = claudeCLI()
		if err != nil {
			return nil, "", "", err
		}
		environment = env("PATH", "HOME", "CLAUDE_CONFIG_DIR")
		if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" && !filepath.IsAbs(dir) {
			return nil, "", "", errors.New("expected an absolute CLAUDE_CONFIG_DIR")
		}
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "--setting-sources", "", "auth", "status", "--json")
		cmd.Dir = r.s.Cwd
		cmd.Env = append(environment, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
		data, err := cmd.Output()
		var auth struct {
			LoggedIn                bool
			AuthMethod, APIProvider string
		}
		if err != nil || json.Unmarshal(data, &auth) != nil || !auth.LoggedIn ||
			auth.AuthMethod != "claude.ai" || auth.APIProvider != "firstParty" {
			return nil, "", "", errors.New("personal Claude needs a Claude account login. Check claude auth status and sign in using claude auth login")
		}
		return environment, binary, "", nil
	default:
		return nil, "", "", errors.New("unknown Claude provider")
	}
}
