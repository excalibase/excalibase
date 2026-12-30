package domain

import "strings"

// The sentences a customer reads when the platform cannot do something and the
// reason is the platform's own business (EXC-1066, EXC-1070). They carry no
// number, node, store, bucket or plan figure: the detail is in the server log.
// They never tell the customer to pick a smaller size, because that would say
// how full the platform is.
const (
	// MsgNoRoom answers a refusal for lack of the platform's room. It does not ask the customer to wait a
	// few minutes, which rarely makes room, and says who can add some (EXC-1376).
	MsgNoRoom  = "There is no room right now" + noRoomHelp
	noRoomHelp = ", and nothing was changed. To have it added, contact support."
	// MsgNoRoomForCopies, MsgNoRoomForChange and MsgNoRoomToRestore answer refusals that waiting a few
	// minutes does not lift, so they do not ask the customer to.
	MsgNoRoomForCopies = "There is no room to run this many copies of the database. Nothing was changed. Contact support if you need them."
	MsgNoRoomForChange = "There is no room to make this change. Nothing was changed. Contact support if you need it."
	MsgNoRoomToRestore = "There is no room to restore or copy this database. Nothing was changed. Contact support."
	// MsgNoRoomForDatabase is why an accepted database failed for lack of room (EXC-1198).
	MsgNoRoomForDatabase = "There is no room for this database right now. Retry later, or contact support."
	// MsgSpaceUncheckedForDatabase is why an accepted database failed where the room could not be counted.
	MsgSpaceUncheckedForDatabase = "We could not check the free space for this database. Retry in a minute, or contact support."
	// The two above for a database added to a project, which has no retry of its own.
	MsgNoRoomForAddedDatabase         = "There is no room for this database right now. The rest of the project was not changed. Try again later, or contact support."
	MsgSpaceUncheckedForAddedDatabase = "We could not check the free space for this database. The rest of the project was not changed. Try again in a minute."
	// MsgNoRoomToGrow answers a bigger disk its server has no room for. Waiting does not make room.
	MsgNoRoomToGrow = "There is no room to make this disk bigger. The disk was not changed. Contact support if you need more space."
	// MsgPlatformBusy answers a step the platform database had no connection for in time.
	MsgPlatformBusy = "the platform is busy; retry shortly"
	// MsgNoRoomYet answers a start or a deploy the platform has no room to run now.
	MsgNoRoomYet = "We can't start this right now. Please try again in a few minutes or contact support."
	// MsgTryAgain answers a failure the customer cannot act on.
	MsgTryAgain = "We could not do this right now. Please try again, or contact support."
)

// ForAddedDatabase is a stored create reason as it reads for a database added to a project. The stored text is
// never changed: the rollback log names it, and the retry and the backup purge match by it.
func ForAddedDatabase(reason string) string {
	for created, added := range map[string]string{MsgNoRoomForDatabase: MsgNoRoomForAddedDatabase, MsgSpaceUncheckedForDatabase: MsgSpaceUncheckedForAddedDatabase} {
		if rest, found := strings.CutPrefix(reason, created); found {
			return added + rest
		}
	}
	return reason
}

// NoRoom is the refusal that names what the customer asked for. asked is in the customer's own terms (a
// plan, a number of copies), never a server, a figure of ours or a total.
func NoRoom(asked string) string {
	return "You asked for " + asked + ". There is no room for this size right now" + noRoomHelp
}

// MsgNotJudged is what a caller reads when a read the platform needed failed (EXC-1422).
const MsgNotJudged = "service temporarily unavailable; try again"
