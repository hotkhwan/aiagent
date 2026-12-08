package web

import (
	"strings"
	"testing"
)

// A room user's Accounts panel always offers their own AI sign-ins: it no
// longer stops at "shared with the admin" when Business Mode is off, and a
// room still on the host's shared Claude token is told its own goes first.
func TestUserAccountsOfferOwnSignInWhateverBusinessMode(t *testing.T) {
	app := readWebFile(t, "app.js")
	draw := jsFunc(t, app, "drawUserAccounts")
	if strings.Contains(draw, "biz.enabled") || strings.Contains(app, "sharedWithAdmin") {
		t.Error("the user's sign-ins are still gated on Business Mode")
	}
	if !strings.Contains(draw, "api('/accounts')") {
		t.Error("the panel does not read the room's accounts")
	}
	if !strings.Contains(jsFunc(t, app, "accountCard"), "a.shared ?") {
		t.Error("the card does not say the shared Claude token is in use")
	}
}

// An admin-duty account starts in its own room, and may list every user's
// phones.
func TestRoomAdminStartsInItsOwnRoom(t *testing.T) {
	app := readWebFile(t, "app.js")
	if !strings.Contains(jsFunc(t, app, "poll"), "if (st.me.role === 'admin' && st.me.osUser) { st.as = st.me.osUser") {
		t.Error("an admin-duty account does not land in its own room")
	}
	if !strings.Contains(jsFunc(t, app, "drawDevices"), "'?scope=all'") {
		t.Error("an admin-duty account cannot list every user's phones")
	}
}
