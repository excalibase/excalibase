package docbrowser

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/auth"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
)

var (
	ErrInvalid          = errors.New("invalid request")
	ErrDocumentNotFound = errors.New("document not found")
	ErrProjectNotFound  = errors.New("project not found")
	ErrNotDocumentDB    = errors.New("this project was not created with DocumentDB")
	ErrNotServable      = errors.New("the project's database is not running")
	ErrUnavailable      = errors.New("The database cannot be reached right now.")                                            //nolint:staticcheck // shown to the user as written
	ErrTimeout          = errors.New("The database did not answer in time. It may not be reachable right now.")              //nolint:staticcheck // shown to the user as written
	ErrDatabaseFailed   = errors.New("The database could not do this. It may be unreachable right now, or it hit an error.") //nolint:staticcheck // shown to the user as written
	errNothingChanged   = errors.New("Nothing was changed.")                                                                 //nolint:staticcheck // shown to the user as written
	ErrOutcomeUnknown   = errors.New("The change may or may not have been applied. Reload and check before doing it again.") //nolint:staticcheck // shown to the user as written
)

// QueryError is the gateway refusing what was asked of it. Its message is
// about the caller's own query, so it is safe and useful to show.
type QueryError struct {
	Message  string
	Conflict bool
}

func (e *QueryError) Error() string { return e.Message }

// The gateway's codes for a database that is not there: its host cannot be reached, or it is shutting down.
const (
	gatewayHostUnreachable    = 6
	gatewayShutdownInProgress = 91
)

// The gateway marks its internal errors with the request they were, and says
// the second text when it has no reason to give.
var activityID = regexp.MustCompile(`^\[ActivityId=[^\]]*\]\s*`)

const gatewayNoReason = "An unexpected internal error has occurred"

// noReasonGiven is an error that could be anything, the database being down included, whatever its code: the
// gateway also sends it for a full connection pool. One with words of its own, such as a program limit, is a
// refusal of what was asked.
func noReasonGiven(err error) bool {
	return strings.HasPrefix(activityID.ReplaceAllString(rawServerMessage(err), ""), gatewayNoReason)
}

// loginFailed is the driver not getting past its own login, before any command.
func loginFailed(err error) bool {
	var login *auth.Error
	return errors.As(err, &login)
}

// changeFailure is a change that was not made or not answered: the reason,
// then what that means for the change.
type changeFailure struct{ reason, after error }

func (f *changeFailure) Error() string   { return f.reason.Error() + " " + f.after.Error() }
func (f *changeFailure) Unwrap() []error { return []error{f.reason, f.after} }

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// causedBy keeps the driver's error in the chain under one of ours.
const causedBy = "%w: %w"

// classify turns a driver error into one the API can answer with. Anything
// that is not the server's verdict on the query is reported without detail,
// since a network error names the gateway's internal address.
func classify(err error) error {
	if err == nil || errors.Is(err, ErrDocumentNotFound) {
		return err
	}
	// Before the timeouts: the driver reads this answer's code as one.
	if refusedAsReadOnly(err) {
		return fmt.Errorf(causedBy, ErrReadOnly, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || mongo.IsTimeout(err) {
		return fmt.Errorf(causedBy, ErrTimeout, err)
	}
	// Before the gateway's verdicts: a refused login says nothing about the query.
	if loginFailed(err) {
		return fmt.Errorf(causedBy, ErrUnavailable, err)
	}
	if lostConnection(err) {
		return fmt.Errorf(causedBy, ErrUnavailable, err)
	}
	if unconfirmed(err) {
		return fmt.Errorf("%w %w: %v", ErrOutcomeUnknown, ErrUnavailable, err)
	}
	var serverErr mongo.ServerError
	answered := errors.As(err, &serverErr)
	if answered && (serverErr.HasErrorCode(gatewayHostUnreachable) || serverErr.HasErrorCode(gatewayShutdownInProgress)) {
		return fmt.Errorf(causedBy, ErrUnavailable, err)
	}
	if answered && noReasonGiven(err) {
		return fmt.Errorf("%w %w: %w", ErrDatabaseFailed, ErrUnavailable, err)
	}
	if mongo.IsDuplicateKeyError(err) {
		// Its words are about the caller's own values, which stay readable.
		return &QueryError{Message: rawServerMessage(err), Conflict: true}
	}
	if answered {
		return &QueryError{Message: serverMessage(err)}
	}
	return fmt.Errorf(causedBy, ErrUnavailable, err)
}

// lostConnection is the driver's own report of a connection that failed, which
// it dresses as a command error: no gateway said it, and it names the address.
func lostConnection(err error) bool {
	var cmd mongo.CommandError
	return errors.As(err, &cmd) && (cmd.Code == 0 || cmd.HasErrorLabel("NetworkError"))
}

// unconfirmed is a write the gateway made and could not confirm. Its words are
// about the database's own members, not about what was asked.
func unconfirmed(err error) bool {
	var write mongo.WriteException
	if errors.As(err, &write) {
		return write.WriteConcernError != nil && len(write.WriteErrors) == 0
	}
	var command driver.WriteCommandError
	return errors.As(err, &command) && command.WriteConcernError != nil && len(command.WriteErrors) == 0
}

// addresses are what a gateway's message may name of the inside: IPv4,
// bracketed IPv6 and cluster service names, with their ports. An array position
// such as items[0] is none of these.
var addresses = regexp.MustCompile(`(\b(\d{1,3}\.){3}\d{1,3}|\[[0-9a-fA-F]*:[0-9a-fA-F:.]*\]|` +
	`\b[\w-]+\.[\w-]+\.svc(\.cluster\.local)?\b|\blocalhost\b)(:\d+)?`)

func serverMessage(err error) string {
	return addresses.ReplaceAllString(activityID.ReplaceAllString(rawServerMessage(err), ""), "(address)")
}

func rawServerMessage(err error) string {
	var cmd mongo.CommandError
	if errors.As(err, &cmd) {
		return cmd.Message
	}
	var write mongo.WriteException
	if errors.As(err, &write) && len(write.WriteErrors) > 0 {
		return write.WriteErrors[0].Message
	}
	return err.Error()
}

// mayHaveApplied says what a failed change means: one that never left changed
// nothing, and one that was not answered may have been applied.
func mayHaveApplied(err error) error {
	if errors.Is(err, ErrOutcomeUnknown) {
		return err
	}
	if neverSent(err) || errors.Is(err, ErrGatewayNotReady) || errors.Is(err, ErrReadOnly) {
		return &changeFailure{reason: err, after: errNothingChanged}
	}
	if !errors.Is(err, ErrTimeout) && !errors.Is(err, ErrUnavailable) {
		return err
	}
	return &changeFailure{reason: err, after: ErrOutcomeUnknown}
}

// neverSent is a failure from before the command was written: no gateway to
// send to, no free connection, one that could not be opened, a failed login, or
// a pool the driver paused after one.
func neverSent(err error) bool {
	var unreached topology.ServerSelectionError
	var queued topology.WaitQueueTimeoutError
	var paused driver.RetryablePoolError
	var network *net.OpError
	return loginFailed(err) || errors.As(err, &unreached) || errors.As(err, &queued) || errors.As(err, &paused) || (errors.As(err, &network) && network.Op == "dial")
}

// PublicMessage is what a caller may be told about err.
func PublicMessage(err error) string {
	var failed *changeFailure
	if errors.As(err, &failed) {
		return PublicMessage(failed.reason) + " " + failed.after.Error()
	}
	var queryErr *QueryError
	if errors.As(err, &queryErr) {
		return queryErr.Message
	}
	for _, known := range []error{ErrOutcomeUnknown, ErrDiskFullOurs, ErrDiskFull, ErrReadOnly, ErrDatabaseFailed, ErrTimeout, ErrUnavailable, ErrGatewayNotReady, ErrSingleHostUnwired, ErrNotServable, ErrNotDocumentDB, ErrProjectNotFound, ErrDocumentNotFound} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if errors.Is(err, ErrInvalid) {
		return err.Error()
	}
	return "the document browser failed"
}
