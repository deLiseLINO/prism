package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/deLiseLINO/prism/internal/providers/openaierr"
)

// Model listing failures reach the Providers page as they are, so each one
// names the address or the account and what to check.

func noAccountToList(providerID string) error {
	return fmt.Errorf("Provider %s has no account ready to load models with. Add, select or resume one under Accounts, then refresh.", providerID)
}

func listingUnreachable(baseURL string, err error) error {
	cause := err
	var failed *url.Error
	if errors.As(err, &failed) {
		cause = failed.Err
	}
	return fmt.Errorf("Prism couldn't reach %s. Check the address and that the provider is running, then refresh. Cause: %w", listingHost(baseURL), cause)
}

// listingRejected quotes the provider's own message when it sent one. An HTML
// page from a gateway in front of the provider says nothing useful and is
// left out.
func listingRejected(baseURL string, resp *http.Response) error {
	host, status := listingHost(baseURL), fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	text := fmt.Sprintf("%s answered %s.", host, status)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		text = fmt.Sprintf("%s refused the request, %s. Check the API key, then refresh.", host, status)
	}
	captured, _ := openaierr.Capture(resp)
	if said := openaierr.Text(captured.Reported); said != "" && !bytes.HasPrefix(bytes.TrimSpace(captured.Body), []byte("<")) {
		text += " It said: " + said
	}
	return errors.New(text)
}

func listingHost(baseURL string) string {
	if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return baseURL
}
