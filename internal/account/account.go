// SPDX-License-Identifier: GPL-3.0-or-later

// Package account tells apart what comes from different Immich accounts.
// Albums, tags and assets are known by their Immich id; those of any account
// but the main one carry the account's id after an "@".
//
// The mark sits inside the id, not in a field of its own, because releases up
// to v0.8.3 drop fields they do not know from the files they write.
package account

import "strings"

// Main is the account a release up to v0.8.3 knows as its only one. Its ids
// stay as they are in Immich, so nothing those releases wrote needs changing.
const Main = ""

// Ref is the name of an album, tag or asset of an account.
func Ref(id, account string) string {
	if account == Main {
		return id
	}
	return id + "@" + account
}

// Split takes a Ref apart.
func Split(ref string) (id, account string) {
	id, account, _ = strings.Cut(ref, "@")
	return id, account
}

// ID is the Immich id in a Ref.
func ID(ref string) string { id, _ := Split(ref); return id }

// Of is the account a Ref belongs to.
func Of(ref string) string { _, a := Split(ref); return a }
