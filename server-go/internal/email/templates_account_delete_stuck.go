package email

// The one mail to the holder of a delete-now that could not finish within a day (EXC-1127). It says what is
// left in the holder's own words: their projects and organizations by name, nothing of how they are removed.

const deletionStuckHTML = accountDeleteHTMLOpen + `<p>You asked us to delete your {{.ProductName}} account ({{.UserEmail}}) now. It is not finished yet.</p>
{{if .StuckProjects}}<p>These projects are taking longer than expected to remove:</p>
<ul>{{range .StuckProjects}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{if .StuckOrgs}}<p>These organizations now have other members, so they cannot be deleted together with your account:</p>
<ul>{{range .StuckOrgs}}<li>{{.}}</li>{{end}}</ul>{{end}}
<p>Your account is already switched off and you are signed out everywhere. Our team has been told and is working on it. You do not need to do anything. You will get another message when your account and everything in it has been deleted.</p>
` + accountDeleteHTMLClose

const deletionStuckText = `You asked us to delete your {{.ProductName}} account ({{.UserEmail}}) now. It is not finished yet.
{{if .StuckProjects}}
These projects are taking longer than expected to remove:
{{range .StuckProjects}}
- {{.}}{{end}}
{{end}}{{if .StuckOrgs}}
These organizations now have other members, so they cannot be deleted together with your account:
{{range .StuckOrgs}}
- {{.}}{{end}}
{{end}}
Your account is already switched off and you are signed out everywhere. Our team has been told and is working on it. You do not need to do anything. You will get another message when your account and everything in it has been deleted.
`

// BuildAccountDeletionStuckEmail renders the notice that a delete-now is taking longer than expected.
func BuildAccountDeletionStuckEmail(d AccountDeletionData) (Message, error) {
	d, err := prepareAccountDeletionMail(d)
	if err != nil {
		return Message{}, err
	}
	subject := "Deleting your " + d.ProductName + accountSuffix + " is taking longer than expected"
	return renderSignIn(deletionStuckHTML, deletionStuckText, subject, "account_delete_stuck", d.ProductName, d)
}
