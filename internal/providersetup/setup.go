// Package providersetup adds one provider to omp and OpenCode from a personal
// setup link, without Prism. Both clients read the model list themselves
// afterwards.
package providersetup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/deLiseLINO/prism/internal/integrations"
)

// Options is the machine the setup runs on.
type Options struct {
	Env  integrations.Env
	Home string
	Out  io.Writer
	// LookPath finds a client's program; nil means exec.LookPath.
	LookPath func(string) (string, error)
}

// document is what a setup link serves.
type document struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	BaseURL   string            `json:"base_url"`
	APIKey    string            `json:"api_key"`
	ModelAPIs map[string]string `json:"model_apis"`
}

var (
	idRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	keyRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// parseLink splits <address>/u/<key>. Errors never quote the link: it
// carries the key.
func parseLink(raw string) (link, address string, err error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	i := strings.LastIndex(raw, "/u/")
	if i < 0 || !keyRe.MatchString(raw[i+3:]) || !safeURL(raw) {
		return "", "", errors.New("this is not a setup link; copy the whole command again")
	}
	return raw, raw[:i], nil
}

// safeURL allows plain http only on this machine.
func safeURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && ip != nil && ip.IsLoopback()
}

func fetch(ctx context.Context, link string) (document, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return document{}, errors.New("the setup link can't be read")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		// url.Error quotes the address, and the address has the key.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return document{}, fmt.Errorf("the provider does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return document{}, errors.New("this link no longer works; get a new one")
	}
	if resp.StatusCode != http.StatusOK {
		return document{}, fmt.Errorf("the provider answered %s", resp.Status)
	}
	var d document
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		return document{}, errors.New("the provider sent settings that can't be read")
	}
	if !idRe.MatchString(d.ID) || !keyRe.MatchString(d.APIKey) || !safeURL(d.BaseURL) {
		return document{}, errors.New("the provider sent incomplete settings")
	}
	if d.Name == "" {
		d.Name = d.ID
	}
	return d, nil
}

// Add connects the provider behind link to every client found.
func Add(ctx context.Context, o Options, rawLink string) error {
	link, address, err := parseLink(rawLink)
	if err != nil {
		return err
	}
	d, err := fetch(ctx, link)
	if err != nil {
		return err
	}
	return o.each("added "+d.Name,
		func(path string) error {
			return outcome(integrations.WriteOmpDiscovery(integrations.LocalIO{}, path, d.ID,
				integrations.OmpDiscoverySpec{BaseURL: d.BaseURL, APIKey: d.APIKey, ModelAPIs: d.ModelAPIs}))
		},
		func(bin string) error {
			// Logins pile up, even for the same link, so the earlier ones go
			// once the new one works.
			old, listErr := logins(ctx, bin, address)
			if out, err := exec.CommandContext(ctx, bin, "auth", "login", link).CombinedOutput(); err != nil {
				return fmt.Errorf("login failed: %w\n%s", err, strings.ReplaceAll(string(out), d.APIKey, "***"))
			}
			if listErr != nil {
				return fmt.Errorf("connected, but earlier logins could not be checked: %w", listErr)
			}
			return logout(ctx, bin, old)
		})
}

// Remove undoes Add. It works with a link whose key was replaced.
func Remove(ctx context.Context, o Options, rawLink string) error {
	_, address, err := parseLink(rawLink)
	if err != nil {
		return err
	}
	return o.each("removed",
		func(path string) error {
			id, err := integrations.FindOmpProvider(integrations.LocalIO{}, path, address+"/v1")
			if err != nil || id == "" {
				return err
			}
			return outcome(integrations.RemoveOmpDiscovery(integrations.LocalIO{}, path, id))
		},
		func(bin string) error {
			old, err := logins(ctx, bin, address)
			if err != nil {
				return err
			}
			return logout(ctx, bin, old)
		})
}

// each runs the step of every installed client. One failure does not stop the
// other client.
func (o Options) each(done string, omp, openCode func(string) error) error {
	look := o.LookPath
	if look == nil {
		look = exec.LookPath
	}
	found, failed := false, false
	report := func(client string, err error) {
		found = true
		if err != nil {
			failed = true
			fmt.Fprintf(o.Out, "✗ %s: %v\n", client, err)
			return
		}
		fmt.Fprintf(o.Out, "✓ %s: %s\n", client, done)
	}
	dir, err := integrations.OmpAgentDir(o.Env, o.Home)
	if err != nil {
		report("omp", err)
	} else if _, lookErr := look("omp"); lookErr == nil || exists(dir) {
		report("omp", omp(integrations.OmpModelsConfigPath(dir, exists)))
	}
	if bin, err := look("opencode"); err == nil {
		report("OpenCode", openCode(bin))
	}
	switch {
	case !found:
		return errors.New("neither omp nor OpenCode is installed here")
	case failed:
		return errors.New("not everything worked, see above")
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func outcome(out integrations.WriteOutcome, err error) error {
	if err == nil && out.Kind == integrations.OutcomeRefused {
		return errors.New(out.Reason)
	}
	return err
}

type login struct{ target, credential string }

// logins lists OpenCode's stored logins made from any setup link of address.
func logins(ctx context.Context, bin, address string) ([]login, error) {
	out, err := exec.CommandContext(ctx, bin, "auth", "list", "--format", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("opencode auth list: %w", err)
	}
	var list []struct {
		ID          string `json:"id"`
		Connections []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, errors.New("opencode auth list: unexpected answer")
	}
	var found []login
	for _, e := range list {
		if !strings.HasPrefix(e.ID, address+"/u/") {
			continue
		}
		for _, c := range e.Connections {
			if c.Type == "credential" {
				found = append(found, login{e.ID, c.ID})
			}
		}
	}
	return found, nil
}

func logout(ctx context.Context, bin string, old []login) error {
	for _, l := range old {
		if err := exec.CommandContext(ctx, bin, "auth", "logout", l.target, l.credential).Run(); err != nil {
			return fmt.Errorf("an earlier login could not be removed: %w", err)
		}
	}
	return nil
}
