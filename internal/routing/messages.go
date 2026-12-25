package routing

import (
	"errors"
	"fmt"

	"github.com/deLiseLINO/prism/internal/account"
	"github.com/deLiseLINO/prism/internal/canon"
)

// NoTargetMessage tells an API client that nothing serves model. A known
// model is a combo whose members are all off or gone. A single model that is
// turned off looks the same to the planner as one that never existed, so the
// other text covers both.
func NoTargetMessage(model canon.ModelID, known bool) string {
	if known {
		return fmt.Sprintf("None of the models behind %q are available in Prism. Check them under Providers.", model)
	}
	return fmt.Sprintf("Prism has no enabled model named %q. Check the name, or turn it on in Prism under Providers.", model)
}

// noAccountMessage names the provider and the fix for an acquire that found
// no usable account.
func noAccountMessage(provider account.ProviderID, err error) string {
	var unavailable *account.AcquireError
	if errors.As(err, &unavailable) {
		switch unavailable.Reason {
		case account.WrongProvider:
			return fmt.Sprintf("The account selected for provider %q belongs to another provider. Select a different one in Prism under Accounts.", provider)
		case account.SelectionRequired:
			return fmt.Sprintf("Provider %q has several accounts and none is selected. Select one in Prism under Accounts.", provider)
		case account.AccountPaused:
			return fmt.Sprintf("The account selected for provider %q is paused. Run \"prism accounts resume <account>\", or select another in Prism under Accounts.", provider)
		case account.AccountNeedsReauth:
			return fmt.Sprintf("The account selected for provider %q needs a new sign-in. Sign in again in Prism under Accounts.", provider)
		}
	}
	return fmt.Sprintf("Prism has no usable account for provider %q. Add or select one in Prism under Accounts.", provider)
}
