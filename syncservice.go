// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // sizes for imageSize
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dhcgn/picture-frame-control/internal/account"
	"github.com/dhcgn/picture-frame-control/internal/frameo"
	"github.com/dhcgn/picture-frame-control/internal/frameo/pb"
	"github.com/dhcgn/picture-frame-control/internal/i18n"
	"github.com/dhcgn/picture-frame-control/internal/immich"
	"github.com/dhcgn/picture-frame-control/internal/store"
	"github.com/dhcgn/picture-frame-control/internal/syncplan"
)

// errFrameFull is the code a frame answers with when its storage is full.
// It is not in the app's protobuf enum; it has been seen in the wild.
const errFrameFull pb.Error_Code = 12

// SyncService mirrors each frame's albums and tags onto it.
type SyncService struct {
	store    *store.Store
	frames   *FrameService
	immich   *ImmichService
	dataDir  string // manifests live in dataDir/manifests
	cacheDir string // prepared media lives in cacheDir/media
	emit     func(name string, data any)

	mu       sync.Mutex
	cancel   context.CancelFunc        // set while a sync runs
	albumsOf map[string][]immich.Album // asset (account.Ref) -> its albums, for captions
}

// SyncProgress is emitted as "sync:progress".
type SyncProgress struct {
	Frame string `json:"frame"`
	Phase string `json:"phase"` // "prepare", "delete", "send", "check", "done"
	Done  int    `json:"done"`
	Total int    `json:"total"`
	Item  string `json:"item"`
}

// SyncLog is emitted as "sync:log".
type SyncLog struct {
	Time  string `json:"time"`
	Frame string `json:"frame"`
	Level string `json:"level"` // "info", "warn", "error"
	Text  string `json:"text"`
}

func (s *SyncService) log(frame, level, format string, args ...any) {
	s.emit("sync:log", SyncLog{Time: time.Now().Format("15:04:05"), Frame: frame, Level: level, Text: fmt.Sprintf(format, args...)})
}

func (s *SyncService) manifestPath(frameID string) string {
	return manifestPath(s.dataDir, frameID)
}

// manifestPath is where the record of what this app sent to a frame lives.
func manifestPath(dataDir, frameID string) string {
	return filepath.Join(dataDir, "manifests", frameID+".json")
}

// FramePlan is what the next sync would do on one frame.
type FramePlan struct {
	FrameID   string   `json:"frameId"`
	Error     string   `json:"error"` // why this frame cannot sync now
	Keep      int      `json:"keep"`
	Send      int      `json:"send"`
	Delete    int      `json:"delete"`
	Foreign   []string `json:"foreign"` // photos on the frame this app did not send
	Skipped   int      `json:"skipped"` // videos, until they are supported
	OverLimit int      `json:"overLimit"`
	CanDelete bool     `json:"canDelete"`

	Accounts   []AccountPhotos `json:"accounts"`   // who supplies what belongs on the frame
	Duplicates int             `json:"duplicates"` // photos several accounts have; the frame gets them once
	Removed    int             `json:"removed"`    // of Delete: from accounts no longer set up
}

// AccountPhotos is an account's share of a frame.
type AccountPhotos struct {
	Account string `json:"account"`
	Photos  int    `json:"photos"`
	State   string `json:"state"` // as in Account; unless "ok" the photos just stay, not counted in Keep
	Error   string `json:"error"` // in words, when State is not "ok"
}

type prepared struct {
	frame     store.Frame
	accounts  []source
	away      map[string]error // account id -> why it cannot be asked now
	shared    map[string]bool  // checksums of files several accounts have
	plan      syncplan.Plan
	manifest  *syncplan.Manifest
	skipped   int
	canManage bool
}

// prepare works out the plan for one frame from the Immich accounts, the
// frame itself and the manifest. An account that cannot be asked does not
// hold up the others: what it put on the frame just stays.
func (s *SyncService) prepare(ctx context.Context, id string, accounts []source) (*prepared, error) {
	f, err := s.store.Frame(id)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, errors.New(i18n.T("Immich ist noch nicht verbunden. Server und API-Key in den Einstellungen eintragen",
			"Immich is not connected yet. Enter server and API key in the settings"))
	}
	p := &prepared{frame: f, accounts: accounts, away: map[string]error{}}
	away := map[string]bool{}
	var found [][]syncplan.Asset
	for _, a := range accounts {
		src := f.Sources.Of(a.ID)
		if src.Empty() {
			continue // no need to ask: nothing of this account belongs on the frame
		}
		err := a.err
		if err == nil {
			var assets []syncplan.Asset
			var skipped int
			if assets, skipped, err = s.wanted(ctx, a, f, src); err == nil {
				found = append(found, assets)
				p.skipped += skipped
				continue
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		away[a.ID], p.away[a.ID] = true, err
	}
	wanted, shared := syncplan.Merge(found)
	p.shared = shared

	onFrame := map[int64]bool{}
	if _, err := s.frames.do(ctx, id, true, func(fc *frameo.Client) error {
		info, err := fc.GetInfo(ctx)
		if err != nil {
			return err
		}
		if !frameo.Granted(info, frameo.PermissionView) {
			return errors.New(i18n.T("Die App darf die Bilder auf diesem Frame nicht sehen. Berechtigung im Frame anfragen",
				"The app may not see the photos on this frame. Request the permission in the frame"))
		}
		p.canManage = frameo.Granted(info, frameo.PermissionManage)
		items, err := fc.ListMedia(ctx)
		for _, m := range items {
			onFrame[m.GetMediaId()] = true
		}
		return err
	}); err != nil {
		return nil, err
	}

	if p.manifest, err = syncplan.Load(s.manifestPath(id)); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("Sync-Stand nicht lesbar", "Sync record unreadable"), err)
	}
	p.plan = syncplan.Compute(wanted, p.manifest.Entries, onFrame, f.Limit, away)
	return p, nil
}

// wanted lists what an account's albums and tags put on a frame, with the
// captions. skipped counts the videos that cannot go.
func (s *SyncService) wanted(ctx context.Context, from source, f store.Frame, src store.Sources) (wanted []syncplan.Asset, skipped int, err error) {
	albums := ids(src.Albums)
	assets, err := from.client.Assets(ctx, albums, ids(src.Tags), f.CaptionPeople)
	if err != nil {
		return nil, 0, err
	}
	peopleOf := map[string]string{} // asset -> "Danny (30), Maria (4)"
	ffmpeg := s.store.Config().FFmpeg != ""
	years := map[string]int{}
	for _, a := range assets {
		video := a.Type == immich.Video
		// Videos need ffmpeg, and Frameo takes none shorter than 4 s.
		if video && (!ffmpeg || a.Length() > 0 && a.Length() < videoMin) {
			skipped++
			continue
		}
		id := account.Ref(a.ID, from.ID)
		wanted = append(wanted, syncplan.Asset{ID: id, Checksum: a.Checksum, Taken: takenAt(a), Name: a.OriginalFileName, Video: video, Length: a.Length()})
		years[id] = localYear(a)
		if f.CaptionPeople {
			peopleOf[id] = peopleCaption(a.People, localTakenAt(a))
		}
	}
	if f.Caption == "album" {
		if err := s.albumCaptions(ctx, from.client, wanted, albums); err != nil {
			return nil, 0, err
		}
		for i := range wanted {
			wanted[i].Caption = withYear(wanted[i].Caption, years[wanted[i].ID])
		}
	}
	for i := range wanted {
		wanted[i].Caption = joinCaption(wanted[i].Caption, peopleOf[wanted[i].ID])
	}
	return wanted, skipped, nil
}

// albumCaptions gives each asset the name of an Immich album it is in,
// however it was selected (album or tag). Immich answers that per asset, so
// the answers are kept for the session.
func (s *SyncService) albumCaptions(ctx context.Context, c *immich.Client, assets []syncplan.Asset, selected []string) error {
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i := range assets {
		wg.Go(func() {
			s.mu.Lock()
			albums, ok := s.albumsOf[assets[i].ID]
			s.mu.Unlock()
			if !ok {
				sem <- struct{}{}
				var err error
				albums, err = c.AlbumsOf(ctx, account.ID(assets[i].ID))
				<-sem
				if err != nil {
					mu.Lock()
					firstErr = cmp.Or(firstErr, err)
					mu.Unlock()
					return
				}
				// ponytail: session cache; an album renamed in Immich shows after a restart
				s.mu.Lock()
				if s.albumsOf == nil {
					s.albumsOf = map[string][]immich.Album{}
				}
				s.albumsOf[assets[i].ID] = albums
				s.mu.Unlock()
			}
			assets[i].Caption = pickAlbum(albums, selected)
		})
	}
	wg.Wait()
	if firstErr != nil {
		return fmt.Errorf("%s: %w", i18n.T("Albumnamen für die Bildunterschrift nicht geladen", "Could not load album names for the captions"), firstErr)
	}
	return nil
}

// pickAlbum chooses the album to caption a photo with: one of the frame's
// own albums if the photo is in one, else any; among several, the smallest,
// which is usually the more specific ("Hochzeit Anna" rather than "Best of").
func pickAlbum(albums []immich.Album, selected []string) string {
	best := -1
	for i, a := range albums {
		if best < 0 {
			best = i
			continue
		}
		in, bestIn := slices.Contains(selected, a.ID), slices.Contains(selected, albums[best].ID)
		if in && !bestIn || in == bestIn && a.AssetCount < albums[best].AssetCount {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return albums[best].Name
}

// yearRe finds a year (1900-2050) that is not part of a longer digit run.
var yearRe = regexp.MustCompile(`(?:^|\D)(19\d{2}|20[0-4]\d|2050)(?:\D|$)`)

// withYear appends the year to an album name that has none of its own.
func withYear(album string, year int) string {
	if album == "" || year == 0 || yearRe.MatchString(album) {
		return album
	}
	return album + " " + strconv.Itoa(year)
}

// localYear is the year the photo was taken, by the wall clock where it was
// taken, so a New Year's Eve photo is not filed under the wrong year. 0 if unknown.
func localYear(a immich.Asset) int {
	if t := localTakenAt(a); !t.IsZero() {
		return t.Year()
	}
	return 0
}

// takenAt is when the photo was taken, as the frame should file it.
func takenAt(a immich.Asset) time.Time {
	for _, s := range []string{a.FileCreatedAt, a.LocalDateTime} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// localTakenAt is the wall-clock time where the photo was taken, which is
// what a person's age on that day depends on (a New Year's Eve photo must not
// count a year too many because of UTC). It falls back to the UTC moment.
func localTakenAt(a immich.Asset) time.Time {
	for _, s := range []string{a.LocalDateTime, a.FileCreatedAt} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ageOn is the full years between a "YYYY-MM-DD" birth date and the day at.
// It reports false for a missing or unreadable date, an unknown photo date or
// a birth after the photo.
func ageOn(birth string, at time.Time) (int, bool) {
	b, err := time.Parse(time.DateOnly, birth)
	if err != nil || at.IsZero() {
		return 0, false
	}
	age := at.Year() - b.Year()
	if at.Month() < b.Month() || at.Month() == b.Month() && at.Day() < b.Day() {
		age--
	}
	if age < 0 {
		return 0, false
	}
	return age, true
}

// manyPeople is the number of people from which the caption shortens names to
// their initial.
const manyPeople = 5

// peopleCaption lists the named, visible people assigned to a photo with their
// age on the day it was taken: "Danny (30), Maria (4)". From manyPeople on only
// the initial is shown: "D (30), M (4)". A person without a usable birth date
// is listed without age. The order is alphabetical, so the caption stays the
// same from sync to sync and does not make the photo go out again.
func peopleCaption(people []immich.Person, taken time.Time) string {
	var shown []immich.Person
	for _, p := range people {
		if name := strings.TrimSpace(p.Name); name != "" && !p.Hidden {
			p.Name = name
			shown = append(shown, p)
		}
	}
	// ponytail: byte order, so names starting with a non-ASCII letter come last; collation if that matters
	slices.SortStableFunc(shown, func(a, b immich.Person) int { return strings.Compare(a.Name, b.Name) })
	parts := make([]string, len(shown))
	for i, p := range shown {
		name := p.Name
		if len(shown) >= manyPeople {
			r, _ := utf8.DecodeRuneInString(name)
			name = strings.ToUpper(string(r))
		}
		parts[i] = name
		if age, ok := ageOn(p.BirthDate, taken); ok {
			parts[i] += fmt.Sprintf(" (%d)", age)
		}
	}
	return strings.Join(parts, ", ")
}

// joinCaption puts the people after the album name; either may be empty.
func joinCaption(album, people string) string {
	if album == "" || people == "" {
		return album + people
	}
	return album + " + " + people
}

// FramePhotos is how many photos of something are on a frame.
type FramePhotos struct {
	FrameID string `json:"frameId"`
	Photos  int    `json:"photos"`
}

// PhotosOf counts, frame by frame, the photos an account put there, by what
// the last syncs recorded. Frames without any are left out.
func (s *SyncService) PhotosOf(accountID string) []FramePhotos {
	out := []FramePhotos{}
	for _, f := range s.store.Config().Frames {
		m, err := syncplan.Load(s.manifestPath(f.ID))
		if err != nil {
			continue
		}
		n := 0
		for _, e := range m.Entries {
			if account.Of(e.AssetID) == accountID {
				n++
			}
		}
		if n > 0 {
			out = append(out, FramePhotos{FrameID: f.ID, Photos: n})
		}
	}
	return out
}

// Preview works out, without changing anything, what a sync would do on
// each frame.
func (s *SyncService) Preview(ctx context.Context, frameIDs []string) []FramePlan {
	accounts := s.immich.open(ctx)
	out := make([]FramePlan, len(frameIDs))
	for i, id := range frameIDs {
		out[i] = FramePlan{FrameID: id}
		p, err := s.prepare(ctx, id, accounts)
		if err != nil {
			out[i].Error = err.Error()
			continue
		}
		out[i].Keep, out[i].Send, out[i].Delete = len(p.plan.Keep), len(p.plan.Send), len(p.plan.Delete)
		out[i].Skipped, out[i].OverLimit, out[i].CanDelete = p.skipped, p.plan.OverLimit, p.canManage
		out[i].Accounts, out[i].Duplicates, out[i].Removed = p.shares()
		for _, m := range p.plan.Foreign {
			out[i].Foreign = append(out[i].Foreign, strconv.FormatInt(m, 10))
		}
	}
	return out
}

// shares sums the plan up by account.
func (p *prepared) shares() (from []AccountPhotos, duplicates, removed int) {
	n := map[string]int{}
	for _, a := range p.plan.Wanted {
		n[account.Of(a.ID)]++
		if p.shared[a.Checksum] {
			duplicates++
		}
	}
	for _, e := range p.plan.Away {
		n[account.Of(e.AssetID)]++
	}
	known := map[string]bool{}
	for _, a := range p.accounts {
		known[a.ID] = true
		share := AccountPhotos{Account: a.ID, Photos: n[a.ID], State: stateOK}
		if err := p.away[a.ID]; err != nil {
			share.State, share.Error = stateOf(err), reason(a.Account, err)
		} else if share.Photos == 0 {
			continue
		}
		from = append(from, share)
	}
	for _, e := range p.plan.Delete {
		if !known[account.Of(e.AssetID)] {
			removed++
		}
	}
	return from, duplicates, removed
}

// RunFrame is one frame to sync, with the foreign photos the user agreed to
// delete. Force replaces every photo this app sent, even unchanged ones, so
// they are prepared afresh with the current settings.
type RunFrame struct {
	FrameID       string   `json:"frameId"`
	DeleteForeign []string `json:"deleteForeign"`
	Force         bool     `json:"force"`
}

// FrameResult is what a sync did on one frame.
type FrameResult struct {
	FrameID   string `json:"frameId"`
	Sent      int    `json:"sent"`
	Deleted   int    `json:"deleted"`
	Failed    int    `json:"failed"`
	Full      bool   `json:"full"`
	Cancelled bool   `json:"cancelled"`
	Error     string `json:"error"`
}

// Run syncs the frames one after another and returns what happened on
// each. Progress and a log are emitted as events while it runs.
func (s *SyncService) Run(ctx context.Context, frames []RunFrame) ([]FrameResult, error) {
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return nil, errors.New(i18n.T("Ein Sync läuft bereits", "A sync is already running"))
	}
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}()

	accounts := s.immich.open(ctx)
	// ponytail: frames run one after another; one goroutine per frame if the total time hurts
	out := make([]FrameResult, 0, len(frames))
	for _, rf := range frames {
		r := s.runFrame(ctx, rf, accounts)
		if r.Error != "" {
			s.log(rf.FrameID, "error", "%s", r.Error)
		}
		s.emit("sync:progress", SyncProgress{Frame: rf.FrameID, Phase: "done", Done: r.Sent, Total: r.Sent})
		out = append(out, r)
	}
	return out, nil
}

// Cancel stops a running sync after the photo in transfer. What was sent
// stays recorded.
func (s *SyncService) Cancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *SyncService) runFrame(ctx context.Context, rf RunFrame, accounts []source) FrameResult {
	id := rf.FrameID
	res := FrameResult{FrameID: id}
	s.emit("sync:progress", SyncProgress{Frame: id, Phase: "prepare"})
	p, err := s.prepare(ctx, id, accounts)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	m := p.manifest
	from, _, _ := p.shares()
	client := map[string]*immich.Client{}
	for _, a := range accounts {
		client[a.ID] = a.client
		if i := slices.IndexFunc(from, func(x AccountPhotos) bool { return x.Account == a.ID && x.State != stateOK }); i >= 0 {
			s.log(id, "warn", i18n.T("%s: %s. Auf dem Frame bleibt von diesem Konto alles, wie es ist: %s", "%s: %s. What this account has on the frame stays as it is: %s"),
				a.DisplayName(), from[i].Error, i18n.Photos(from[i].Photos))
		}
	}
	if rf.Force {
		// Without "manage" the old copies would stay next to the new ones.
		if !p.canManage {
			res.Error = i18n.T("Alles neu senden braucht die Berechtigung „Verwalten“", "Resending everything needs the \"manage\" permission")
			return res
		}
		s.log(id, "info", i18n.T("Alles von dieser App neu senden: %s", "Resending everything from this app: %s"), i18n.Photos(len(p.plan.Keep)))
		p.plan.Delete = append(p.plan.Delete, p.plan.Keep...)
		p.plan.Keep, p.plan.Send = nil, p.plan.Wanted
	}
	s.log(id, "info", i18n.T("%s: %d bleiben, %d senden, %d löschen", "%s: %d stay, %d to send, %d to delete"),
		p.frame.DisplayName(), len(p.plan.Keep)+len(p.plan.Away), len(p.plan.Send), len(p.plan.Delete))

	// Delete first: it makes room for what follows.
	var del []int64
	for _, e := range p.plan.Delete {
		del = append(del, e.MediaID)
	}
	foreign := map[int64]bool{}
	for _, f := range p.plan.Foreign {
		foreign[f] = true
	}
	for _, f := range rf.DeleteForeign {
		// Only photos that are foreign now, never something sent since the preview.
		if n, err := strconv.ParseInt(f, 10, 64); err == nil && foreign[n] {
			del = append(del, n)
		}
	}
	switch {
	case len(del) > 0 && !p.canManage:
		s.log(id, "warn", i18n.T("%s nicht gelöscht: Der App fehlt die Berechtigung „Verwalten“",
			"%s not deleted: the app lacks the \"manage\" permission"), i18n.Photos(len(del)))
	case len(del) > 0:
		s.emit("sync:progress", SyncProgress{Frame: id, Phase: "delete", Total: len(del)})
		if _, err := s.frames.do(ctx, id, false, func(c *frameo.Client) error { return c.DeleteMedia(ctx, del) }); err != nil {
			res.Error = i18n.T("Löschen fehlgeschlagen: ", "Deleting failed: ") + err.Error()
			return res
		}
		m.Remove(del...)
		res.Deleted = len(del)
		s.log(id, "info", i18n.T("%s gelöscht", "%s deleted"), i18n.Photos(len(del)))
	}
	m.RemoveEntries(p.plan.Stale)
	m.Relabel(p.plan.Keep)
	if err := m.Save(); err != nil {
		res.Error = i18n.T("Sync-Stand nicht speicherbar: ", "Could not save the sync record: ") + err.Error()
		return res
	}

	if len(p.plan.Send) > 0 {
		if w, h, _, ok := s.shrinkTo(p.frame); ok {
			s.log(id, "info", i18n.T("ImageMagick verkleinert die Bilder auf %d×%d (%s)", "ImageMagick shrinks the photos to %d×%d (%s)"), w, h, strings.ToUpper(shrinkFormat))
		}
		if slices.ContainsFunc(p.plan.Send, func(a syncplan.Asset) bool { return a.Video }) {
			w, h := videoBox(p.frame)
			if compact(p.frame) {
				s.log(id, "info", i18n.T("ffmpeg wandelt die Videos kompakt um: höchstens %d×%d, konstante Bildrate, bis 4:59", "ffmpeg converts the videos compactly: at most %d×%d, constant frame rate, up to 4:59"), w, h)
			} else {
				s.log(id, "info", i18n.T("ffmpeg wandelt die Videos um: höchstens %d×%d, 30 fps, bis 4:59", "ffmpeg converts the videos: at most %d×%d, 30 fps, up to 4:59"), w, h)
			}
		}
	}
	var sent []syncplan.Entry
	for i, a := range p.plan.Send {
		if ctx.Err() != nil {
			res.Cancelled = true
			s.log(id, "warn", i18n.T("Abgebrochen. %d von %d gesendet", "Cancelled. %d of %d sent"), i, len(p.plan.Send))
			break
		}
		s.emit("sync:progress", SyncProgress{Frame: id, Phase: "send", Done: i, Total: len(p.plan.Send), Item: a.Name})
		c := client[account.Of(a.ID)]
		var fit bool
		var sendTo func(*frameo.Client) (int64, error)
		var variant string
		var size int
		if a.Video {
			var video, thumb string
			video, thumb, variant, size, err = s.videoFile(ctx, c, a, p.frame)
			if err == nil {
				fit = s.fitsFile(ctx, p.frame, thumb) // the still has the video's size
			}
			sendTo = func(fc *frameo.Client) (int64, error) {
				return fc.SendVideo(ctx, frameo.Video{Path: video, Thumb: thumb, Taken: a.Taken, Fit: fit, Caption: a.Caption})
			}
		} else {
			var path string
			path, variant, size, err = s.mediaFile(ctx, c, a, p.frame)
			if err == nil {
				fit = s.fitsFile(ctx, p.frame, path)
			}
			sendTo = func(fc *frameo.Client) (int64, error) {
				return fc.SendPhoto(ctx, frameo.Photo{Path: path, Taken: a.Taken, Fit: fit, Caption: a.Caption})
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				continue // the next round reports the cancel
			}
			res.Failed++
			s.log(id, "error", i18n.T("%s: nicht vorbereitet: %v", "%s: could not be prepared: %v"), a.Name, err)
			continue
		}
		var mediaID int64
		_, err = s.frames.do(ctx, id, false, func(fc *frameo.Client) (err error) {
			mediaID, err = sendTo(fc)
			return err
		})
		if fe, ok := errors.AsType[*frameo.FrameError](err); ok && fe.Code == errFrameFull {
			res.Full = true
			s.log(id, "warn", i18n.T("Der Frame ist voll. %s nicht gesendet, die älteren", "The frame is full. %s not sent, the older ones"), i18n.Photos(len(p.plan.Send)-i))
			break
		}
		if err != nil {
			res.Failed++
			s.log(id, "error", i18n.T("%s: Senden fehlgeschlagen: %v", "%s: sending failed: %v"), a.Name, err)
			continue
		}
		e := syncplan.Entry{AssetID: a.ID, Checksum: a.Checksum, Variant: variant, Caption: a.Caption, MediaID: mediaID, Taken: a.Taken.UnixMilli(), Bytes: size, SentAt: time.Now().UTC()}
		m.Entries = append(m.Entries, e)
		if err := m.Save(); err != nil {
			res.Error = i18n.T("Sync-Stand nicht speicherbar: ", "Could not save the sync record: ") + err.Error()
			return res
		}
		sent = append(sent, e)
		res.Sent++
	}
	if len(sent) > 0 {
		s.emit("sync:progress", SyncProgress{Frame: id, Phase: "check"})
		s.reconcile(ctx, id, m, sent)
	}
	s.log(id, "info", i18n.T("%s fertig: %d gesendet, %d gelöscht, %d fehlgeschlagen", "%s done: %d sent, %d deleted, %d failed"),
		p.frame.DisplayName(), res.Sent, res.Deleted, res.Failed)
	return res
}

// reconcile checks that the photos just sent are listed on the frame under
// the ids this client gave them, as a real frame did for all 131 photos of a
// first sync. Should a frame file them under its own ids, they are matched by
// the capture date this client set.
func (s *SyncService) reconcile(ctx context.Context, id string, m *syncplan.Manifest, sent []syncplan.Entry) {
	var items []*pb.MediaMetaData
	if _, err := s.frames.do(ctx, id, true, func(c *frameo.Client) (err error) {
		items, err = c.ListMedia(ctx)
		return err
	}); err != nil {
		s.log(id, "warn", i18n.T("ID-Abgleich nicht möglich: %v", "Could not check the ids: %v"), err)
		return
	}
	listed := map[int64]bool{}
	byTaken := map[int64][]int64{}
	known := map[int64]bool{}
	for _, e := range m.Entries {
		known[e.MediaID] = true
	}
	for _, it := range items {
		listed[it.GetMediaId()] = true
		if !known[it.GetMediaId()] {
			byTaken[it.GetCaptureDate()] = append(byTaken[it.GetCaptureDate()], it.GetMediaId())
		}
	}
	direct, matched, missing := 0, 0, 0
	for _, e := range sent {
		if listed[e.MediaID] {
			direct++
			continue
		}
		if cands := byTaken[e.Taken]; len(cands) > 0 {
			i := slices.IndexFunc(m.Entries, func(x syncplan.Entry) bool { return x.AssetID == e.AssetID && x.MediaID == e.MediaID })
			m.Entries[i].MediaID = cands[0]
			byTaken[e.Taken] = cands[1:]
			matched++
			continue
		}
		missing++
	}
	if err := m.Save(); err != nil {
		s.log(id, "error", i18n.T("Sync-Stand nicht speicherbar: %v", "Could not save the sync record: %v"), err)
	}
	level := "info"
	if matched+missing > 0 {
		level = "warn"
	}
	s.log(id, level, i18n.T("ID-Abgleich: %d unter der gesendeten ID gefunden, %d über das Aufnahmedatum, %d nicht gefunden",
		"ID check: %d found under the id sent, %d by capture date, %d not found"), direct, matched, missing)
}

// shrinkTo is the screen ImageMagick shrinks photos for on this frame and the
// variant that makes, or ok false when photos go as Immich's preview: without
// ImageMagick, or before the frame reported its screen.
func (s *SyncService) shrinkTo(f store.Frame) (w, h int, variant string, ok bool) {
	w, h = screenOf(f)
	if s.store.Config().Magick == "" || w == 0 || h == 0 {
		return 0, 0, "", false
	}
	mode := "cover"
	if f.Scale == "fit" {
		mode = "fit"
	}
	return w, h, fmt.Sprintf("%s-%dx%d-%s-q%d", shrinkFormat, w, h, mode, shrinkQuality), true
}

// screenOf is the frame's screen as it hangs: a frame mounted portrait swaps
// width and height. Zero until the frame has reported it.
func screenOf(f store.Frame) (w, h int) {
	if f.Rotate {
		return f.Screen.H, f.Screen.W
	}
	return f.Screen.W, f.Screen.H
}

// smartMarginPercent is how much longer than its short side a photo's long
// side must be to count as landscape or portrait; closer to square than that,
// cropping it to a wide screen throws away too much.
const smartMarginPercent = 10

// fits reports whether the frame shows a w×h photo whole (Fit) rather than
// cropped to fill the screen. The smart mode crops photos that match the
// screen's orientation and fits the others; an unknown size or screen crops.
func fits(f store.Frame, w, h int) bool {
	switch f.Scale {
	case "fit":
		return true
	case "smart":
		sw, sh := screenOf(f)
		if w == 0 || h == 0 || sw == 0 || sh == 0 {
			return false
		}
		matches := (w > h) == (sw >= sh) && max(w, h)*100 >= min(w, h)*(100+smartMarginPercent)
		return !matches
	}
	return false
}

// fitsFile decides the Fit flag for a prepared file. Only the flag depends on
// the mode: the file is encoded as for crop. ImageMagick's output (WebP) is
// sized by magick itself; it was shrunk in proportion, so its shape is the photo's.
func (s *SyncService) fitsFile(ctx context.Context, f store.Frame, path string) bool {
	if f.Scale != "smart" {
		return f.Scale == "fit"
	}
	w, h, ok := imageSize(path)
	if m := s.store.Config().Magick; !ok && m != "" {
		w, h, _ = identify(ctx, m, path)
	}
	return fits(f, w, h)
}

// covers reports whether a w×h photo fills a sw×sh screen without being
// enlarged: in both directions where the frame crops, in one where it fits.
func covers(w, h, sw, sh int, fit bool) bool {
	if fit {
		return w >= sw || h >= sh
	}
	return w >= sw && h >= sh
}

// imageSize reads the size of a JPEG, PNG or GIF from its header, as the photo
// is shown: a JPEG whose EXIF orientation turns it a quarter swaps the sides.
// (Immich's preview is already upright; the full-size original is not.)
func imageSize(path string) (w, h int, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	c, format, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0, false
	}
	w, h = c.Width, c.Height
	if format == "jpeg" {
		if _, err := f.Seek(0, io.SeekStart); err == nil && exifQuarterTurn(f) {
			w, h = h, w
		}
	}
	return w, h, true
}

// exifQuarterTurn reports whether a JPEG's EXIF orientation (tag 0x0112,
// values 5 to 8) displays it turned by a quarter, so width and height swap.
// Anything unreadable counts as upright.
func exifQuarterTurn(r io.Reader) bool {
	br := bufio.NewReader(r)
	if soi, _ := br.Peek(2); len(soi) < 2 || soi[0] != 0xff || soi[1] != 0xd8 {
		return false
	}
	_, _ = br.Discard(2)
	for {
		var hdr [4]byte // marker, segment length
		if _, err := io.ReadFull(br, hdr[:]); err != nil || hdr[0] != 0xff {
			return false
		}
		n := int(binary.BigEndian.Uint16(hdr[2:])) - 2
		if hdr[1] == 0xda || n < 0 { // start of scan: no EXIF after this
			return false
		}
		if hdr[1] != 0xe1 { // not APP1
			if _, err := br.Discard(n); err != nil {
				return false
			}
			continue
		}
		seg := make([]byte, n)
		if _, err := io.ReadFull(br, seg); err != nil || len(seg) < 14 || string(seg[:6]) != "Exif\x00\x00" {
			return false
		}
		tiff := seg[6:]
		var bo binary.ByteOrder = binary.BigEndian
		if string(tiff[:2]) == "II" {
			bo = binary.LittleEndian
		}
		ifd := int(bo.Uint32(tiff[4:]))
		if ifd < 8 || ifd+2 > len(tiff) {
			return false
		}
		for i, cnt := 0, int(bo.Uint16(tiff[ifd:])); i < cnt && ifd+2+12*(i+1) <= len(tiff); i++ {
			e := tiff[ifd+2+12*i:]
			if bo.Uint16(e) == 0x0112 {
				return bo.Uint16(e[8:]) >= 5 && bo.Uint16(e[8:]) <= 8
			}
		}
		return false
	}
}

// mediaFile returns a file ready to send for the asset. With ImageMagick it is
// the full-size image (the original, for formats a browser shows) shrunk to
// the frame's screen, encoded once rather than on top of Immich's JPEG
// preview; the full-size download goes once it is converted, as it is large.
// Without ImageMagick it is the smallest rendition that fills the screen.
// What is sent stays in the cache, so frames with the same screen and scaling
// share it.
// ponytail: the cache only grows; a "clear cache" button when it gets big
func (s *SyncService) mediaFile(ctx context.Context, c *immich.Client, a syncplan.Asset, f store.Frame) (path, variant string, size int, err error) {
	base := s.cacheBase(a)
	w, h, shrunk, ok := s.shrinkTo(f)
	if !ok {
		return s.source(ctx, c, a.ID, base, f)
	}
	out := base + "_" + shrunk + "." + shrinkFormat
	if st, err := os.Stat(out); err == nil {
		return out, shrunk, int(st.Size()), nil
	}

	path, variant, size, err = s.fetch(ctx, c, a.ID, base, "fullsize")
	if err != nil {
		return "", "", 0, err
	}
	if err := shrink(ctx, s.store.Config().Magick, path, out, w, h, f.Scale == "fit"); err != nil {
		if ctx.Err() != nil {
			return "", "", 0, ctx.Err()
		}
		s.log(f.ID, "warn", i18n.T("%s: ImageMagick fehlgeschlagen, sende das Bild aus Immich unverändert: %v",
			"%s: ImageMagick failed, sending the photo from Immich as it is: %v"), a.Name, err)
		return path, variant, size, nil
	}
	_ = os.Remove(path)
	st, err := os.Stat(out)
	if err != nil {
		return "", "", 0, err
	}
	return out, shrunk, int(st.Size()), nil
}

// cacheBase is where the files prepared from one version of an asset start:
// renditions and conversions add "_<what>.<ext>".
func (s *SyncService) cacheBase(a syncplan.Asset) string {
	return filepath.Join(s.cacheDir, "media", a.ID+"_"+strings.NewReplacer("/", "_", "+", "-", "=", "").Replace(a.Checksum))
}

// source returns the smallest rendition from Immich that fills the frame's
// screen without the frame enlarging it: the preview, or the full-size image
// where the preview falls short -- a portrait photo on a landscape Full HD
// frame, say, which the preview's 1440 pixels cannot cover. A preview whose
// size cannot be read counts as falling short.
func (s *SyncService) source(ctx context.Context, c *immich.Client, id, base string, f store.Frame) (path, variant string, size int, err error) {
	path, variant, size, err = s.fetch(ctx, c, id, base, "preview")
	if err != nil {
		return "", "", 0, err
	}
	sw, sh := screenOf(f)
	if w, h, ok := imageSize(path); sw == 0 || ok && covers(w, h, sw, sh, f.Scale == "fit") {
		return path, variant, size, nil
	}
	return s.fetch(ctx, c, id, base, "fullsize")
}

// fetch returns a rendition of the asset ("preview" or "fullsize") from the
// cache, downloading it the first time.
func (s *SyncService) fetch(ctx context.Context, c *immich.Client, id, base, rendition string) (path, variant string, size int, err error) {
	base += "_" + rendition
	if hit, _ := filepath.Glob(base + ".*"); len(hit) > 0 {
		if st, err := os.Stat(hit[0]); err == nil {
			return hit[0], rendition + "-" + strings.TrimPrefix(filepath.Ext(hit[0]), "."), int(st.Size()), nil
		}
	}
	data, ext, err := c.Thumbnail(ctx, account.ID(id), rendition)
	if err != nil {
		return "", "", 0, err
	}
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		return "", "", 0, err
	}
	path = base + "." + ext
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", "", 0, err
	}
	return path, rendition + "-" + cmp.Or(ext, "jpg"), len(data), nil
}
