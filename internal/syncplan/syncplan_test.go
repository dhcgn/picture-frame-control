// SPDX-License-Identifier: GPL-3.0-or-later

package syncplan

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func ids[T any](xs []T, id func(T) string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = id(x)
	}
	slices.Sort(out)
	return out
}

func TestCompute(t *testing.T) {
	wanted := []Asset{
		{ID: "new", Checksum: "n"},
		{ID: "same", Checksum: "s"},
		{ID: "changed", Checksum: "c2"},
		{ID: "removedOnFrame", Checksum: "r"},
	}
	manifest := []Entry{
		{AssetID: "same", Checksum: "s", MediaID: 1},
		{AssetID: "changed", Checksum: "c1", MediaID: 2},
		{AssetID: "removedOnFrame", Checksum: "r", MediaID: 3}, // deleted by hand on the frame
		{AssetID: "unwanted", Checksum: "u", MediaID: 4},       // left the album
		{AssetID: "neverSeen", Checksum: "x", MediaID: 0},      // id never learned
	}
	onFrame := map[int64]bool{1: true, 2: true, 4: true, 99: true}

	p := Compute(wanted, manifest, onFrame, 0, nil)

	entry := func(e Entry) string { return e.AssetID }
	if got := ids(p.Keep, entry); !slices.Equal(got, []string{"same"}) {
		t.Errorf("Keep = %v", got)
	}
	if got := ids(p.Delete, entry); !slices.Equal(got, []string{"changed", "unwanted"}) {
		t.Errorf("Delete = %v", got)
	}
	if got := ids(p.Stale, entry); !slices.Equal(got, []string{"neverSeen", "removedOnFrame"}) {
		t.Errorf("Stale = %v", got)
	}
	// Send keeps the wanted order (newest first).
	if got := []string{p.Send[0].ID, p.Send[1].ID, p.Send[2].ID}; len(p.Send) != 3 || !slices.Equal(got, []string{"new", "changed", "removedOnFrame"}) {
		t.Errorf("Send = %v", p.Send)
	}
	if !slices.Equal(p.Foreign, []int64{99}) {
		t.Errorf("Foreign = %v", p.Foreign)
	}
}

// Turning captions on resends what is already there; unchanged captions keep it.
func TestComputeCaptionChangeResends(t *testing.T) {
	m := []Entry{{AssetID: "a", Checksum: "c", MediaID: 1}, {AssetID: "b", Checksum: "c", MediaID: 2, Caption: "Urlaub"}}
	on := map[int64]bool{1: true, 2: true}
	p := Compute([]Asset{{ID: "a", Checksum: "c", Caption: "Urlaub"}, {ID: "b", Checksum: "c", Caption: "Urlaub"}}, m, on, 0, nil)
	if len(p.Delete) != 1 || p.Delete[0].AssetID != "a" || len(p.Send) != 1 || p.Send[0].ID != "a" || len(p.Keep) != 1 {
		t.Errorf("plan = %+v", p)
	}
}

// Nothing wanted means everything this app sent goes, and nothing else.
func TestComputeEmptySelectionDeletesOnlyOurs(t *testing.T) {
	p := Compute(nil, []Entry{{AssetID: "a", MediaID: 1}}, map[int64]bool{1: true, 2: true}, 0, nil)
	if len(p.Delete) != 1 || len(p.Send) != 0 || !slices.Equal(p.Foreign, []int64{2}) {
		t.Errorf("plan = %+v", p)
	}
}

func TestManifestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m", "frame.json")
	m, err := Load(path)
	if err != nil || len(m.Entries) != 0 {
		t.Fatalf("Load missing = %v, %v", m, err)
	}
	m.Entries = []Entry{{AssetID: "a", MediaID: 1}, {AssetID: "b", MediaID: 2}, {AssetID: "c", MediaID: 3}}
	m.Remove(2)
	m.RemoveEntries([]Entry{{AssetID: "c", MediaID: 3}})
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	back, err := Load(path)
	if err != nil || len(back.Entries) != 1 || back.Entries[0].AssetID != "a" {
		t.Errorf("reloaded = %+v, %v", back, err)
	}
}

func at(day int) time.Time { return time.Date(2024, 1, day, 0, 0, 0, 0, time.UTC) }

// Of a file two accounts have, the upper account's goes; twins within one
// account stay as they are, and so do assets without a checksum.
func TestMerge(t *testing.T) {
	all, shared := Merge([][]Asset{
		{{ID: "a1", Checksum: "x", Taken: at(1)}, {ID: "a2", Checksum: "x", Taken: at(2)}, {ID: "a3", Taken: at(3)}},
		{{ID: "b1@two", Checksum: "x", Taken: at(9)}, {ID: "b2@two", Checksum: "y", Taken: at(5)}, {ID: "b3@two", Taken: at(4)}},
	})
	var got []string
	for _, a := range all {
		got = append(got, a.ID)
	}
	if want := []string{"b2@two", "b3@two", "a3", "a2", "a1"}; !slices.Equal(got, want) {
		t.Errorf("Merge = %v, want %v, newest first", got, want)
	}
	if len(shared) != 1 || !shared["x"] {
		t.Errorf("shared = %v, want x", shared)
	}
}

// An account that is away keeps what it has on the frame: nothing of it is
// deleted, it takes up room under the limit, and another account does not
// send the same file again.
func TestComputeAccountAway(t *testing.T) {
	manifest := []Entry{
		{AssetID: "a1", Checksum: "1", MediaID: 1},
		{AssetID: "b1@two", Checksum: "2", MediaID: 2},
		{AssetID: "b2@two", Checksum: "3", MediaID: 3},
		{AssetID: "b3@two", Checksum: "4", MediaID: 4}, // deleted by hand on the frame
	}
	on := map[int64]bool{1: true, 2: true, 3: true, 77: true}
	wanted := []Asset{{ID: "new", Checksum: "9"}, {ID: "twin", Checksum: "3"}, {ID: "a1", Checksum: "1"}, {ID: "old", Checksum: "0"}}
	p := Compute(wanted, manifest, on, 4, map[string]bool{"two": true})
	if len(p.Away) != 2 || len(p.Delete) != 0 || len(p.Keep) != 1 || len(p.Stale) != 1 || !slices.Equal(p.Foreign, []int64{77}) {
		t.Errorf("plan = %+v", p)
	}
	if len(p.Send) != 1 || p.Send[0].ID != "new" || p.OverLimit != 1 {
		t.Errorf("Send = %v, over the limit %d; want only the new one and 1", p.Send, p.OverLimit)
	}
	// More away than the limit allows: nothing else goes, nothing away is deleted.
	if p := Compute(wanted, manifest, on, 1, map[string]bool{"two": true}); len(p.Away) != 2 || len(p.Send) != 0 || len(p.Delete) != 1 {
		t.Errorf("under a limit of 1: %+v", p)
	}
}

// When another account supplies a photo from now on, it stays if nothing
// about it changes, and the record names the new supplier. Within one account
// nothing is matched by file: a single account syncs as it always did.
func TestComputeSupplierChanges(t *testing.T) {
	on := map[int64]bool{1: true, 2: true, 3: true}
	m := &Manifest{Entries: []Entry{
		{AssetID: "b1@two", Checksum: "1", Caption: "Sea", MediaID: 1},
		{AssetID: "b2@two", Checksum: "2", Caption: "Sea", MediaID: 2},
		{AssetID: "gone", Checksum: "3", MediaID: 3},
	}}
	p := Compute([]Asset{{ID: "a1", Checksum: "1", Caption: "Sea"}, {ID: "a2", Checksum: "2", Caption: "Coast"}, {ID: "again", Checksum: "3"}}, m.Entries, on, 0, nil)
	if len(p.Keep) != 1 || p.Keep[0].AssetID != "a1" || len(p.Send) != 2 || len(p.Delete) != 2 {
		t.Fatalf("plan = %+v", p)
	}
	m.Relabel(p.Keep)
	if m.Entries[0].AssetID != "a1" || m.Entries[1].AssetID != "b2@two" {
		t.Errorf("after Relabel: %+v", m.Entries)
	}
}
