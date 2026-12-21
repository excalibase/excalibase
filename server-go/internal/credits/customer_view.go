package credits

// CustomerActor is who a customer reads as the author of a grant or an adjustment: the staff member's
// account and what they wrote are the platform's record, never the customer's (EXC-1070).
const CustomerActor = "Excalibase"

// customerReasons are what a customer reads in place of what the staff wrote.
var customerReasons = map[EntryKind]string{
	KindGrantAdmin:  "Credit added by Excalibase",
	KindAdjustAdmin: "Credit adjusted by Excalibase",
}

// ForCustomer is the entry as the org it belongs to reads it. A grant or an adjustment by staff shows the
// platform as its author with a fixed reason; every other line is the platform's own and stays.
func (e Entry) ForCustomer() Entry {
	reason, staffMade := customerReasons[e.Kind]
	if !staffMade {
		return e
	}
	e.Actor, e.Reason, e.Details = CustomerActor, reason, map[string]any{}
	return e
}

func forCustomer(entries []Entry) []Entry {
	shown := make([]Entry, len(entries))
	for i, entry := range entries {
		shown[i] = entry.ForCustomer()
	}
	return shown
}
