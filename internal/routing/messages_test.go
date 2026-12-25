package routing

import (
	"strings"
	"testing"

	"github.com/deLiseLINO/prism/internal/account"
)

// Each cause needs a different fix, so no two of them may read the same.
func TestNoAccountMessageSeparatesTheCauses(t *testing.T) {
	seen := map[string]account.NoAccountReason{}
	for _, reason := range []account.NoAccountReason{account.MissingAccount, account.WrongProvider, account.SelectionRequired, account.AccountPaused, account.AccountNeedsReauth} {
		got := noAccountMessage("codex", &account.AcquireError{Reason: reason})
		if !strings.Contains(got, `"codex"`) {
			t.Errorf("reason %d does not name the provider: %q", reason, got)
		}
		if other, dup := seen[got]; dup {
			t.Errorf("reasons %d and %d read the same: %q", other, reason, got)
		}
		seen[got] = reason
	}
}
