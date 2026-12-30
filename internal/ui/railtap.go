package ui

// A filter badge over the list and the empty list's hint each name the key
// that lifts them. On a phone that key is often one the client has no byte
// for (the archived view is reached through the ctrl+k palette, and the badge
// read `ctrl+k archived view back to acti…`), and the row was not a target.
// So the row is one: a tap on it runs the action it names, the way a tap on
// a footer hint presses its key, and on a phone it says "tap" instead of
// spelling the key. None of these actions destroys anything: each lifts a
// view or opens the new-session picker.

// tapLabel is a phone's hint for a row a tap acts on.
func tapLabel(action string) string {
	return accentStyle.Render("tap") + legendLabelStyle.Render(": "+action)
}
