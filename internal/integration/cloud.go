package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/ttak0422/mimori/v2/internal/resource"
)

// Only configured origins receive credentials. Links in Work records, in
// responses and redirect headers never decide where an HTTP request goes.
type service struct {
	origin, user, token string
}

func (s service) read(ctx context.Context, path string, params url.Values, payload, out any) error {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		method, body = http.MethodPost, bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.origin+path, body)
	if err != nil {
		return errors.New("invalid service URL")
	}
	req.URL.RawQuery = params.Encode()
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.user != "" {
		req.SetBasicAuth(s.user, s.token)
	} else {
		req.Header.Set("Authorization", s.token)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("cannot connect to %s", req.URL.Host)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 429 {
			return errors.New("rate limited; wait before refreshing")
		}
		return fmt.Errorf("%s: HTTP %d %s", req.URL.Host, resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(b) > maxResponse || json.Unmarshal(b, out) != nil {
		return fmt.Errorf("%s: incomplete or invalid JSON response", req.URL.Host)
	}
	return nil
}

var (
	sitePattern    = regexp.MustCompile("^https://[a-zA-Z0-9-]+[.]atlassian[.]net$")
	cloudIDPattern = regexp.MustCompile("^[a-fA-F0-9-]{32,36}$")
	keyPattern     = regexp.MustCompile("^[a-zA-Z0-9_]+-[1-9][0-9]*$")
	slugPattern    = regexp.MustCompile("^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$")
)

func cloud(ctx context.Context, q Query) (Result, error) {
	if strings.HasPrefix(q.Target, "https://") {
		if err := (resource.Reference{Source: q.Source, Target: q.Target}).Validate(); err != nil {
			return Result{}, err
		}
	}
	switch q.Source {
	case "linear":
		token := os.Getenv("MIMORI_LINEAR_API_KEY")
		if token == "" {
			return Result{}, errors.New("set MIMORI_LINEAR_API_KEY to read Linear")
		}
		return linear(ctx, q, service{origin: "https://api.linear.app", token: token})
	case "bitbucket":
		s := service{origin: "https://api.bitbucket.org/2.0", user: os.Getenv("MIMORI_BITBUCKET_EMAIL"), token: os.Getenv("MIMORI_BITBUCKET_TOKEN")}
		if s.token == "" {
			return Result{}, errors.New("set MIMORI_BITBUCKET_TOKEN to read Bitbucket Cloud")
		}
		if s.user == "" {
			s.token = "Bearer " + s.token
		}
		return bitbucket(ctx, q, s)
	default:
		site := strings.TrimSuffix(os.Getenv("MIMORI_ATLASSIAN_SITE"), "/")
		s := service{origin: site, user: os.Getenv("MIMORI_ATLASSIAN_EMAIL"), token: os.Getenv("MIMORI_ATLASSIAN_TOKEN")}
		if !sitePattern.MatchString(site) || s.user == "" || s.token == "" {
			return Result{}, errors.New("set MIMORI_ATLASSIAN_SITE (https://<site>.atlassian.net), MIMORI_ATLASSIAN_EMAIL and MIMORI_ATLASSIAN_TOKEN")
		}
		if id := os.Getenv("MIMORI_ATLASSIAN_CLOUD_ID"); id != "" {
			if !cloudIDPattern.MatchString(id) {
				return Result{}, errors.New("invalid Atlassian Cloud ID")
			}
			s.origin = "https://api.atlassian.com/ex/" + q.Source + "/" + id
		}
		if strings.HasPrefix(q.Target, "https://") && !strings.HasPrefix(q.Target, site+"/") {
			return Result{}, errors.New("reference belongs to a different Atlassian site")
		}
		if q.Source == "jira" {
			return jira(ctx, q, s, site)
		}
		return confluence(ctx, q, s, site)
	}
}

func quoted(term string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(term) + `"`
}
