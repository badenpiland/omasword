package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"omasword/internal/api"
	"omasword/internal/esv"
	"omasword/internal/settings"

	tea "charm.land/bubbletea/v2"
)

var errBusy = errors.New("bolls.life is busy (too many requests)")

func sizedModel(t *testing.T) Model {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m := NewModel()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	return next.(Model)
}

func TestListRetryDelayBacksOff(t *testing.T) {
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second}
	for i, w := range want {
		if got := listRetryDelay(i); got != w {
			t.Errorf("attempt %d: %v, want %v", i, got, w)
		}
	}
}

func TestBooksFailureShowsErrorAndRetries(t *testing.T) {
	m := sizedModel(t)
	next, cmd := m.Update(booksFailedMsg{errBusy})
	m = next.(Model)
	if cmd == nil {
		t.Fatal("a failed books load should schedule a retry")
	}
	if view := m.renderView(); !strings.Contains(view, "Couldn't load books") {
		t.Fatal("books pane should say the load failed, not Loading…")
	}

	next, _ = m.Update(booksLoadedMsg{[]api.Book{{BookID: 1, Name: "Genesis", Chapters: 50}}})
	m = next.(Model)
	if m.booksErr != nil || m.booksRetries != 0 {
		t.Fatalf("a successful load should reset the retry state: err %v retries %d", m.booksErr, m.booksRetries)
	}
}

func TestChapterSuccessDoesNotHideBooksFailure(t *testing.T) {
	m := sizedModel(t)
	next, _ := m.Update(booksFailedMsg{errBusy})
	next, _ = next.(Model).Update(chapterLoadedMsg{verses: []api.Verse{{Verse: 1, Text: "x"}}})
	if m := next.(Model); m.booksErr == nil {
		t.Fatal("the chapter loading must not clear the books failure")
	}
}

func TestTitleUsesRealBookNameBeforeBooksLoad(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := settings.Save(settings.Settings{SelectedTranslation: "ESV", CurrentBook: 48, CurrentChapter: 4}); err != nil {
		t.Fatal(err)
	}
	if m := NewModel(); m.currentBookName != "Galatians" {
		t.Fatalf("book 48 before books load = %q, want Galatians", m.currentBookName)
	}
}

func TestCurrentChapterFailureRetries(t *testing.T) {
	m := sizedModel(t)
	m.currentBook, m.currentChapter = 48, 4

	next, cmd := m.Update(chapterFailedMsg{book: 48, chapter: 4, err: errBusy})
	m = next.(Model)
	if cmd == nil || m.err == nil {
		t.Fatal("a failed current chapter should show the error and schedule a retry")
	}

	// A late failure for a chapter you've already left is not retried.
	if _, cmd := m.Update(chapterFailedMsg{book: 1, chapter: 1, err: errBusy}); cmd != nil {
		t.Fatal("retried a chapter that is no longer current")
	}
	if _, cmd := m.Update(retryChapterMsg{book: 1, chapter: 1}); cmd != nil {
		t.Fatal("reloaded a chapter that is no longer current")
	}
}

func TestESVKeyErrorsAreNotRetried(t *testing.T) {
	for _, err := range []error{esv.ErrNoKey, esv.ErrKeyRejected} {
		m := Model{currentBook: 43, currentChapter: 3}
		cmd, ok := m.handleListLoad(chapterFailedMsg{book: 43, chapter: 3, err: err})
		if !ok || cmd != nil {
			t.Errorf("%v: got a retry, want none", err)
		}
		if m.err != err {
			t.Errorf("%v: error not shown", err)
		}
	}
}

func TestESVRateLimitWaitsItOut(t *testing.T) {
	m := Model{currentBook: 43, currentChapter: 3}
	cmd, _ := m.handleListLoad(chapterFailedMsg{book: 43, chapter: 3, err: &esv.RateError{RetryAfter: time.Hour}})
	if cmd == nil {
		t.Fatal("rate limit was not retried")
	}
}

func TestStaleChapterRepliesAreDropped(t *testing.T) {
	m := sizedModel(t)
	m.selectedTranslation = esv.ID
	m.currentBook, m.currentChapter, m.currentBookName = 23, 40, "Isaiah"
	m.esvPageBook, m.esvPageChapter, m.esvPageStart = 23, 40, 1

	// Load Isaiah 40 first.
	isa40 := []api.Verse{{Book: 23, Chapter: 40, Verse: 1, Text: "Isaiah 40 fixture verse 1."}}
	next, _ := m.Update(chapterLoadedMsg{
		translation: esv.ID, book: 23, chapter: 40, esvPageStart: 1, verses: isa40,
	})
	m = next.(Model)
	if len(m.currentVerses) != 1 || m.currentVerses[0].Text != isa40[0].Text {
		t.Fatalf("Isaiah 40 did not load: %+v", m.currentVerses)
	}

	// A late reply for Isaiah 1 (or another translation, or another ESV page)
	// must not overwrite Isaiah 40.
	stale := []chapterLoadedMsg{
		{translation: esv.ID, book: 23, chapter: 1, esvPageStart: 1, verses: []api.Verse{{Verse: 1, Text: "Isaiah 1 fixture verse 1."}}},
		{translation: "BSB", book: 23, chapter: 40, verses: []api.Verse{{Verse: 1, Text: "BSB fixture verse 1."}}},
		{translation: esv.ID, book: 23, chapter: 40, esvPageStart: 11, verses: []api.Verse{{Verse: 11, Text: "wrong page fixture"}}},
	}
	for _, msg := range stale {
		next, _ = m.Update(msg)
		m = next.(Model)
		if len(m.currentVerses) != 1 || m.currentVerses[0].Text != isa40[0].Text {
			t.Fatalf("stale reply %+v overwrote current chapter: %+v", msg, m.currentVerses)
		}
	}

	// A late failure from a chapter or translation we already left must not
	// surface an error or clear loading on the active chapter.
	m.loading = true
	next, cmd := m.Update(chapterFailedMsg{translation: esv.ID, book: 23, chapter: 1, err: errBusy})
	m = next.(Model)
	if m.err != nil || !m.loading || cmd != nil {
		t.Fatalf("stale chapter failure affected current state: err=%v loading=%v cmd=%v", m.err, m.loading, cmd)
	}
	next, cmd = m.Update(chapterFailedMsg{translation: "BSB", book: 23, chapter: 40, err: errBusy})
	m = next.(Model)
	if m.err != nil || !m.loading || cmd != nil {
		t.Fatalf("stale translation failure affected current state: err=%v loading=%v cmd=%v", m.err, m.loading, cmd)
	}
}
