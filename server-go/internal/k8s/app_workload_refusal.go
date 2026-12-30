package k8s

import (
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// wrappedPair keeps a refusal and its cause in one chain.
const wrappedPair = "%w: %w"

// refuseVariable words a variable that would not render. The customer reads which one, and why only when the
// cause is itself a sentence written for them; the cause stays in the chain, for the log.
func refuseVariable(cause error, format string, args ...any) error {
	why := "it could not be read"
	for _, known := range []error{apphost.ErrSharedVariableUnknown, apphost.ErrPreviewVariableNotShareable} {
		if errors.Is(cause, known) {
			why = known.Error()
		}
	}
	var worded interface{ CustomerSentence() string }
	if errors.As(cause, &worded) {
		why = worded.CustomerSentence()
	}
	refusal := domain.Refuse(ErrRenderApp, format+": %s", append(args, why)...)
	return fmt.Errorf(wrappedPair, refusal, cause)
}
