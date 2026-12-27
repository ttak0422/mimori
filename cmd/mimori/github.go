package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ttak0422/mimori/v2/internal/integration"
)

const githubUsage = "usage: mimori github prepare [PR_OR_ISSUE_URL] | publish --confirm < request.json | logs PR_URL HEAD CHECK_URL"

func githubCommand(args []string, input io.Reader, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch {
	case len(args) == 1 && (args[0] == "--help" || args[0] == "-h"):
		_, err := fmt.Fprintln(out, githubUsage)
		return err
	case (len(args) == 1 || len(args) == 2 && args[1] != "") && args[0] == "prepare":
		target := ""
		if len(args) == 2 {
			target = args[1]
		}
		plan, err := integration.Prepare(ctx, target)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(plan)
	case len(args) == 2 && args[0] == "publish" && args[1] == "--confirm":
		const max = 512 << 10
		b, err := io.ReadAll(io.LimitReader(input, max+1))
		if err != nil || len(b) > max {
			return errors.New("expected a GitHub request under 512 KiB")
		}
		var request integration.Publication
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		if d.Decode(&request) != nil || d.Decode(new(any)) != io.EOF || request.Plan.Actor == "" {
			return errors.New("expected one publication with a verified plan")
		}
		link, err := integration.Publish(ctx, request)
		if err != nil {
			return err
		}
		if err = json.NewEncoder(out).Encode(map[string]string{"url": link}); err != nil {
			return errors.New("GitHub write succeeded; check the destination before retrying")
		}
		return nil
	case len(args) == 4 && args[0] == "logs":
		log, err := integration.FailedLog(ctx, args[1], args[2], args[3])
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]string{"log": log})
	default:
		return errors.New(githubUsage)
	}
}
