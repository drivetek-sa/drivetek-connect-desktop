package drop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeDufs is the part of dufs the protocol uses: folder listings, HEAD, PUT,
// MOVE, MKCOL, DELETE, ?hash and the /.status/busy upload list.
type fakeDufs struct {
	mu    sync.Mutex
	dirs  map[string]bool
	files map[string][]byte // "inbox/name"
	mtime map[string]int64
	busy  string // the upload list's body; "" answers 404
	// corrupt makes downloads differ from the hash (same length).
	corrupt bool
	// grow adds this many bytes to a download, past its listed size;
	// chunked sends it without a Content-Length.
	grow    int
	chunked bool
	// failMove answers this many MOVEs with 412, as if another send had
	// taken the name; failDelete answers DELETE with 403.
	failMove   int
	failDelete bool
	// skew is how far the server's clock (its Date header) is from ours.
	skew time.Duration
	// wait serves /.wait/ like drop-wait (without holding); waitOpen lists
	// "inbox/name" files still being uploaded.
	wait     bool
	waitOpen map[string]bool
	log      []string
}

func newFakeDufs(inboxes ...string) *fakeDufs {
	f := &fakeDufs{dirs: map[string]bool{}, files: map[string][]byte{}, mtime: map[string]int64{}}
	for _, i := range inboxes {
		f.dirs[i] = true
	}
	return f
}

func (f *fakeDufs) put(key string, data []byte, mtime int64) {
	f.files[key] = data
	f.mtime[key] = mtime
}

func (f *fakeDufs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.Trim(r.URL.Path, "/") // already unescaped
	f.log = append(f.log, r.Method+" "+p)
	if f.skew != 0 {
		w.Header().Set("Date", time.Now().Add(f.skew).UTC().Format(http.TimeFormat))
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(p, ".wait/"):
		if !f.wait {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Drop-Wait", "1")
		inbox := strings.TrimPrefix(p, ".wait/")
		if !f.dirs[inbox] {
			http.NotFound(w, r)
			return
		}
		out := WaitResult{Ready: []string{}, TimeMs: time.Now().UnixMilli()}
		for k := range f.files {
			if path.Dir(k) == inbox && !strings.HasPrefix(path.Base(k), ".") && !f.waitOpen[k] {
				out.Ready = append(out.Ready, path.Base(k))
			}
		}
		sort.Strings(out.Ready)
		out.State = strings.Join(out.Ready, "|")
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && p == ".status/busy":
		if f.busy == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, f.busy)
	case r.Method == http.MethodGet && r.URL.Query().Has("json"):
		if p != "" && !f.dirs[p] {
			http.NotFound(w, r)
			return
		}
		var out struct {
			Paths []Entry `json:"paths"`
		}
		if p == "" {
			for d := range f.dirs {
				out.Paths = append(out.Paths, Entry{Name: d, PathType: "Dir"})
			}
		}
		for k, data := range f.files {
			if path.Dir(k) == p {
				out.Paths = append(out.Paths, Entry{Name: path.Base(k), PathType: "File", Mtime: f.mtime[k], Size: int64(len(data))})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && r.URL.Query().Has("hash"):
		data, ok := f.files[p]
		if !ok {
			http.NotFound(w, r)
			return
		}
		sum := sha256.Sum256(data)
		fmt.Fprint(w, hex.EncodeToString(sum[:]))
	case r.Method == http.MethodGet:
		data, ok := f.files[p]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if f.corrupt {
			data = append([]byte("x"), data[1:]...)
		}
		data = append(append([]byte(nil), data...), make([]byte, f.grow)...)
		if f.chunked {
			w.(http.Flusher).Flush()
		}
		_, _ = w.Write(data)
	case r.Method == http.MethodHead:
		if _, ok := f.files[p]; !ok && !f.dirs[p] {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPut:
		if !f.dirs[path.Dir(p)] {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		data := make([]byte, 0, r.ContentLength)
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			data = append(data, buf[:n]...)
			if err != nil {
				break
			}
		}
		f.put(p, data, time.Now().UnixMilli())
		w.WriteHeader(http.StatusCreated)
	case r.Method == "MOVE":
		if f.failMove > 0 {
			f.failMove--
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		u, err := url.Parse(r.Header.Get("Destination"))
		data, ok := f.files[p]
		if err != nil || !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		to := strings.Trim(u.Path, "/")
		if _, taken := f.files[to]; taken && r.Header.Get("Overwrite") == "F" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		delete(f.files, p)
		f.put(to, data, f.mtime[p])
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "MKCOL":
		if f.dirs[p] {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		f.dirs[p] = true
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodDelete && f.failDelete:
		w.WriteHeader(http.StatusForbidden)
	case r.Method == http.MethodDelete:
		if _, ok := f.files[p]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.files, p)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func serve(t *testing.T, f *fakeDufs) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return NewClient(srv.URL + "/")
}

func TestInboxesAndMakeInbox(t *testing.T) {
	f := newFakeDufs("s24", "iphone")
	f.dirs[".setup"] = true
	c := serve(t, f)
	ctx := context.Background()

	if err := c.MakeInbox(ctx, "laptop"); err != nil {
		t.Fatal(err)
	}
	if err := c.MakeInbox(ctx, "laptop"); err != nil {
		t.Fatalf("existing inbox: %v", err)
	}
	got, err := c.Inboxes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"iphone", "laptop", "s24"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("inboxes %v, want %v", got, want)
	}
}

func TestSendNeverOverwrites(t *testing.T) {
	f := newFakeDufs("s24")
	f.put("s24/photo.jpg", []byte("old"), 1)
	f.put("s24/photo (2).jpg", []byte("old2"), 1)
	c := serve(t, f)

	src := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := c.Send(context.Background(), "s24", src)
	if err != nil {
		t.Fatal(err)
	}
	if name != "photo (3).jpg" {
		t.Fatalf("sent as %q", name)
	}
	if string(f.files["s24/photo.jpg"]) != "old" || string(f.files["s24/photo (3).jpg"]) != "new" {
		t.Fatalf("files %v", f.files)
	}
	for k := range f.files {
		if strings.HasSuffix(k, ".part") {
			t.Fatalf("left %s behind", k)
		}
	}
	var sawPart bool
	for _, l := range f.log {
		if strings.HasPrefix(l, "PUT s24/.photo.jpg.") && strings.HasSuffix(l, ".part") {
			sawPart = true
		}
	}
	if !sawPart {
		t.Fatalf("upload did not go through a .part file: %v", f.log)
	}
}

func TestFreeName(t *testing.T) {
	taken := map[string]bool{"a.tar.gz": true, "a.tar (2).gz": true, ".bashrc": true}
	check := func(n string) (bool, error) { return taken[n], nil }
	for in, want := range map[string]string{
		"a.tar.gz": "a.tar (3).gz",
		".bashrc":  ".bashrc (2)",
		"new.txt":  "new.txt",
	} {
		if got, _ := FreeName(in, check); got != want {
			t.Errorf("FreeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReady(t *testing.T) {
	now := int64(1_000_000)
	busy := &Busy{TimeMs: now - 1000, Open: map[string]bool{"laptop/open.bin": true}}
	cases := []struct {
		name string
		e    Entry
		busy *Busy
		want bool
	}{
		{"closed and older than the list", Entry{Name: "a", Mtime: now - 5000}, busy, true},
		{"still open", Entry{Name: "open.bin", Mtime: now - 5000}, busy, false},
		{"written just before the list", Entry{Name: "a", Mtime: now - 1200}, busy, false},
		{"no list, recent", Entry{Name: "a", Mtime: now - 5000}, nil, false},
		{"no list, settled", Entry{Name: "a", Mtime: now - SettleMs}, nil, true},
		{"stale list, recent", Entry{Name: "a", Mtime: now - 5000}, &Busy{TimeMs: now - BusyStaleMs - 1, Open: map[string]bool{}}, false},
	}
	for _, c := range cases {
		if got := Ready(c.e, "laptop", c.busy, now); got != c.want {
			t.Errorf("%s: Ready = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestParseBusy(t *testing.T) {
	b, err := ParseBusy("1700000000123\nlaptop/a.bin\n\ns24/b c.jpg\n")
	if err != nil {
		t.Fatal(err)
	}
	if b.TimeMs != 1700000000123 || !b.Open["laptop/a.bin"] || !b.Open["s24/b c.jpg"] || len(b.Open) != 2 {
		t.Fatalf("%+v", b)
	}
	if _, err := ParseBusy("not a time\n"); err == nil {
		t.Fatal("bad time accepted")
	}
}

func TestCollect(t *testing.T) {
	now := time.Now()
	f := newFakeDufs("laptop", "s24")
	f.busy = fmt.Sprintf("%d\nlaptop/uploading.bin\n", now.UnixMilli())
	f.put("laptop/notes.txt", []byte("hello"), now.UnixMilli()-5000)
	f.put("laptop/uploading.bin", []byte("half"), now.UnixMilli()-5000)
	f.put("laptop/.hidden.part", []byte("x"), now.UnixMilli()-5000)
	f.put("s24/other.txt", []byte("not mine"), now.UnixMilli()-5000)
	c := serve(t, f)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := c.Collect(context.Background(), "laptop", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "notes (2).txt" {
		t.Fatalf("arrivals %+v", got)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "notes (2).txt")); string(data) != "hello" {
		t.Fatalf("saved %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "notes.txt")); string(data) != "existing" {
		t.Fatal("overwrote an existing file")
	}
	if _, ok := f.files["laptop/notes.txt"]; ok {
		t.Fatal("server copy not deleted")
	}
	for _, k := range []string{"laptop/uploading.bin", "laptop/.hidden.part", "s24/other.txt"} {
		if _, ok := f.files[k]; !ok {
			t.Fatalf("%s was taken", k)
		}
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "notes (2).txt,notes.txt" {
		t.Fatalf("folder holds %v", names)
	}
}

func TestCollectHashMismatchLeavesFile(t *testing.T) {
	now := time.Now()
	f := newFakeDufs("laptop")
	f.busy = fmt.Sprintf("%d\n", now.UnixMilli())
	f.put("laptop/a.bin", []byte("data"), now.UnixMilli()-5000)
	f.corrupt = true
	c := serve(t, f)
	dir := t.TempDir()

	got, err := c.Collect(context.Background(), "laptop", dir, nil)
	if len(got) != 0 || !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("got %v, err %v", got, err)
	}
	if _, ok := f.files["laptop/a.bin"]; !ok {
		t.Fatal("deleted from the server after a bad download")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("left %d files in the folder", len(entries))
	}
}

func TestCollectWithoutBusyListWaits(t *testing.T) {
	now := time.Now()
	f := newFakeDufs("laptop")
	f.put("laptop/fresh.bin", []byte("1"), now.UnixMilli()-5000)
	f.put("laptop/old.bin", []byte("2"), now.UnixMilli()-SettleMs-2000)
	c := serve(t, f)

	got, err := c.Collect(context.Background(), "laptop", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "old.bin" {
		t.Fatalf("arrivals %+v", got)
	}
}

func TestURLEscapesSegments(t *testing.T) {
	c := NewClient("https://drop.example.com")
	if got := c.URL("laptop", "a b?c#d/e.txt"); got != "https://drop.example.com/laptop/a%20b%3Fc%23d%2Fe.txt" {
		t.Fatal(got)
	}
}

func TestSafeFileName(t *testing.T) {
	for in, want := range map[string]string{
		"photo.jpg":    "photo.jpg",
		"..\\evil":     "_evil",
		"a/b:c*d?.txt": "a_b_c_d_.txt",
		"...":          "file",
		"CON.txt":      "_CON.txt",
		"aux":          "_aux",
		"console.txt":  "console.txt",
		"trailing. . ": "trailing",
		// Bidi overrides, zero-width and other invisible format characters.
		"evil\u202Etxt.exe": "evil_txt.exe",
		"a\u200Bb.txt":      "a_b.txt",
		// Kept: joiners in emoji and Persian, and Arabic direction marks.
		"\U0001F468\u200D\U0001F469.jpg":                 "\U0001F468\u200D\U0001F469.jpg",
		"\u0645\u06CC\u200C\u062E\u0648\u0627\u0645.txt": "\u0645\u06CC\u200C\u062E\u0648\u0627\u0645.txt",
		"a\u200Fb.txt":       "a\u200Fb.txt",
		"\uFEFFbom.txt":      "_bom.txt",
		"x\u2066y\u2069.pdf": "x_y_.pdf",
		"line\u2028break":    "line_break",
		// C0 and C1 controls.
		"del\x7f.txt":    "del_.txt",
		"nel\u0085.txt":  "nel_.txt",
		"csi\u009b2J.sh": "csi_2J.sh",
		// Windows device names with superscript digits, and the console's.
		"COM\u00B9.txt": "_COM\u00B9.txt",
		"lpt\u00B3":     "_lpt\u00B3",
		"CONIN$":        "_CONIN$",
		"conout$.log":   "_conout$.log",
		"COM\u2074.txt": "COM\u2074.txt",
	} {
		if got := SafeFileName(in); got != want {
			t.Errorf("SafeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInboxNames(t *testing.T) {
	for in, want := range map[string]string{
		"Laptop":          "laptop",
		"laptop.local":    "laptop",
		"DESKTOP-AB12 CD": "desktop-ab12-cd",
		"Sam's MacBook":   "sams-macbook",
		"":                "device",
		"..":              "device",
	} {
		if got := DefaultInbox(in); got != want {
			t.Errorf("DefaultInbox(%q) = %q, want %q", in, got, want)
		}
	}
	if got := InboxName(".hidden"); got != "hidden" {
		t.Errorf("InboxName(.hidden) = %q", got)
	}
}

func TestHistoryKeepsNewest(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state", "received.json")
	for i := 0; i < HistoryKeep+5; i++ {
		if _, err := AppendHistory(p, []Arrival{{Name: fmt.Sprint(i), Time: int64(i)}}); err != nil {
			t.Fatal(err)
		}
	}
	h := LoadHistory(p)
	if len(h) != HistoryKeep || h[0].Name != "5" || h[len(h)-1].Name != fmt.Sprint(HistoryKeep+4) {
		t.Fatalf("history %+v", h)
	}
	if info, _ := os.Stat(p); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
}

func TestSendDotfileAndRace(t *testing.T) {
	f := newFakeDufs("s24")
	c := serve(t, f)
	src := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(src, []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The server hides dot names, so it goes without the dot; the first MOVE
	// finds the name taken by a concurrent send and is retried.
	f.failMove = 1
	name, err := c.Send(context.Background(), "s24", src)
	if err != nil {
		t.Fatal(err)
	}
	if name != "env" || string(f.files["s24/env"]) != "A=1" {
		t.Fatalf("sent as %q: %v", name, f.files)
	}
	for k := range f.files {
		if strings.HasSuffix(k, ".part") {
			t.Fatalf("left %s behind", k)
		}
	}

	// A destination that appears between the check and the move isn't overwritten.
	f.put("s24/env (2)", []byte("other"), 1)
	if name, err = c.Send(context.Background(), "s24", src); err != nil || name != "env (3)" {
		t.Fatalf("second send: %q, %v", name, err)
	}
	if string(f.files["s24/env (2)"]) != "other" {
		t.Fatal("overwrote another send")
	}
}

func TestCollectUndeletedIsReportedAndSkippable(t *testing.T) {
	now := time.Now()
	f := newFakeDufs("laptop")
	f.busy = fmt.Sprintf("%d\n", now.UnixMilli())
	f.put("laptop/a.txt", []byte("data"), now.UnixMilli()-5000)
	f.failDelete = true
	c := serve(t, f)
	dir := t.TempDir()

	got, err := c.Collect(context.Background(), "laptop", dir, nil)
	if !errors.Is(err, ErrNotDeleted) || len(got) != 1 || !got[0].Undeleted {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if data, _ := os.ReadFile(got[0].Path); string(data) != "data" {
		t.Fatal("not saved")
	}
	skip := map[string]bool{got[0].Entry.Key(): true}
	again, err := c.Collect(context.Background(), "laptop", dir, func(e Entry) bool { return skip[e.Key()] })
	if err != nil || len(again) != 0 {
		t.Fatalf("collected again: %+v, %v", again, err)
	}
}

func TestReadyUsesTheServerClock(t *testing.T) {
	// This computer's clock is a minute ahead. The server lists the file as
	// still being written; by the local clock the list would look stale and
	// the file settled.
	f := newFakeDufs("laptop")
	f.skew = -time.Minute
	serverNow := time.Now().Add(f.skew)
	f.busy = fmt.Sprintf("%d\nlaptop/big.iso\n", serverNow.UnixMilli())
	f.put("laptop/big.iso", []byte("partial"), serverNow.UnixMilli()-1000)
	c := serve(t, f)

	got, err := c.Collect(context.Background(), "laptop", t.TempDir(), nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("collected a file still being written: %+v, %v", got, err)
	}
	if d := time.Since(c.ServerNow()); d < 50*time.Second || d > 70*time.Second {
		t.Fatalf("server clock estimate off by %v", d)
	}
}

func TestTruncateName(t *testing.T) {
	long := strings.Repeat("é", 150) + ".jpeg"
	got := truncateName(long, 200)
	if len(got) > 200 || !strings.HasSuffix(got, ".jpeg") || !utf8.ValidString(got) {
		t.Fatalf("%q (%d bytes)", got, len(got))
	}
}

func TestWait(t *testing.T) {
	ctx := context.Background()
	f := newFakeDufs("laptop")
	c := serve(t, f)
	if _, err := c.Wait(ctx, "laptop", "", time.Second); !errors.Is(err, ErrNoWait) {
		t.Fatalf("server without drop-wait: %v", err)
	}
	f.wait = true
	if _, err := c.Wait(ctx, "gone", "", time.Second); !IsNotFound(err) {
		t.Fatalf("missing inbox: %v", err)
	}
	now := time.Now().UnixMilli()
	f.put("laptop/done.txt", []byte("a"), now)
	f.put("laptop/half.bin", []byte("b"), now)
	f.put("laptop/.x.part", []byte("c"), now)
	f.waitOpen = map[string]bool{"laptop/half.bin": true}
	r, err := c.Wait(ctx, "laptop", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Ready, ",") != "done.txt" || r.State == "" {
		t.Fatalf("answer %+v", r)
	}
	if !strings.Contains(f.log[len(f.log)-1], ".wait/laptop") {
		t.Fatalf("asked %v", f.log[len(f.log)-1])
	}
}

// A file the wait reported ready is collected at once, although its last
// write is too recent for the upload list's margin; others are left.
func TestCollectReady(t *testing.T) {
	now := time.Now()
	f := newFakeDufs("laptop")
	f.busy = fmt.Sprintf("%d\n", now.UnixMilli())
	f.put("laptop/just-now.mp4", []byte("video"), now.UnixMilli())
	f.put("laptop/not-named.bin", []byte("x"), now.UnixMilli()-60_000)
	c := serve(t, f)
	dir := t.TempDir()

	got, err := c.Collect(context.Background(), "laptop", dir, nil)
	if err != nil || len(got) != 1 || got[0].Name != "not-named.bin" {
		t.Fatalf("Collect: %+v, %v", got, err)
	}
	got, err = c.CollectReady(context.Background(), "laptop", dir, []string{"just-now.mp4", "missing.txt"}, nil)
	if err != nil || len(got) != 1 || got[0].Name != "just-now.mp4" {
		t.Fatalf("CollectReady: %+v, %v", got, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "just-now.mp4")); string(data) != "video" {
		t.Fatalf("saved %q", data)
	}
	if len(f.files) != 0 {
		t.Fatalf("left on the server: %v", f.files)
	}
	if got, err := c.CollectReady(context.Background(), "laptop", dir, nil, nil); got != nil || err != nil {
		t.Fatalf("nothing ready: %v, %v", got, err)
	}
}

// A file over the size limit isn't downloaded at all; one that turns out
// longer than listed is cut off. Both stay on the server, nothing is left in
// the folder.
func TestCollectSizeLimits(t *testing.T) {
	now := time.Now()
	f := newFakeDufs("laptop")
	f.busy = fmt.Sprintf("%d\n", now.UnixMilli())
	f.put("laptop/big.bin", make([]byte, 10), now.UnixMilli()-5000)
	c := serve(t, f)
	c.MaxSize = 9
	dir := t.TempDir()

	got, err := c.Collect(context.Background(), "laptop", dir, nil)
	if len(got) != 0 || !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over the limit: %+v, %v", got, err)
	}
	for _, l := range f.log {
		if l == "GET laptop/big.bin" {
			t.Fatal("downloaded (or hashed) a file over the limit")
		}
	}
	if fe := FileErrors(err); len(fe) != 1 || fe[0].Entry.Name != "big.bin" {
		t.Fatalf("file errors %v", fe)
	}

	check := func(what string) {
		t.Helper()
		got, err := c.Collect(context.Background(), "laptop", dir, nil)
		if len(got) != 0 || !errors.Is(err, ErrSizeMismatch) {
			t.Fatalf("%s: %+v, %v", what, got, err)
		}
		if _, ok := f.files["laptop/big.bin"]; !ok {
			t.Fatalf("%s: deleted from the server", what)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("%s: left %d files in the folder", what, len(entries))
		}
	}
	c.MaxSize = 0
	f.grow = 1
	check("Content-Length over the listed size")
	f.grow, f.chunked = 1<<20, true
	check("body over the listed size")
}

// A file that keeps failing goes on hold after Max failures, is reported once,
// gets one try per Hold, and is cleared once it arrives.
func TestFailuresHoldAfterRepeatedFailures(t *testing.T) {
	now := time.Now()
	f := newFakeDufs("laptop")
	f.busy = fmt.Sprintf("%d\n", now.UnixMilli())
	f.put("laptop/a.bin", []byte("data"), now.UnixMilli()-5000)
	f.corrupt = true
	c := serve(t, f)
	dir := t.TempDir()
	clock := now
	fails := &Failures{Max: 3, Hold: time.Hour, now: func() time.Time { return clock }}
	downloads := func() int {
		n := 0
		for _, l := range f.log {
			if l == "GET laptop/a.bin" {
				n++ // the download and its ?hash
			}
		}
		return n / 2
	}
	round := func() []*FileError {
		got, err := c.Collect(context.Background(), "laptop", dir, fails.Skip)
		return fails.Record(got, err)
	}

	for i := 1; i <= 3; i++ {
		held := round()
		if want := map[bool]int{true: 1, false: 0}[i == 3]; len(held) != want {
			t.Fatalf("round %d: %d held, want %d", i, len(held), want)
		}
	}
	if held := round(); len(held) != 0 || downloads() != 3 {
		t.Fatalf("on hold: %d held, %d downloads", len(held), downloads())
	}
	clock = clock.Add(time.Hour)
	if held := round(); len(held) != 0 || downloads() != 4 {
		t.Fatalf("after the hold: %d held again, %d downloads", len(held), downloads())
	}
	if !fails.Skip(Entry{Name: "a.bin", Size: 4, Mtime: f.mtime["laptop/a.bin"]}) {
		t.Fatal("not on hold again after another failure")
	}
	clock = clock.Add(time.Hour)
	f.corrupt = false
	got, err := c.Collect(context.Background(), "laptop", dir, fails.Skip)
	if err != nil || len(got) != 1 {
		t.Fatalf("after the fix: %+v, %v", got, err)
	}
	fails.Record(got, err)
	if len(fails.count) != 0 || len(fails.until) != 0 {
		t.Fatalf("not cleared: %v %v", fails.count, fails.until)
	}

	// Over the size limit: on hold at once.
	f.put("laptop/huge.iso", make([]byte, 100), now.UnixMilli()-5000)
	c.MaxSize = 10
	if held := round(); len(held) != 1 || !errors.Is(held[0], ErrTooLarge) {
		t.Fatalf("too large: held %v", held)
	}
}

func TestCheckRedirectStaysOnServer(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "elsewhere")
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, other.URL+"/x", http.StatusFound)
		case "/here":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			fmt.Fprint(w, "ok")
		}
	}))
	t.Cleanup(srv.Close)
	hc := &http.Client{CheckRedirect: CheckRedirect}
	if resp, err := hc.Get(srv.URL + "/away"); err == nil {
		resp.Body.Close()
		t.Fatal("followed a redirect to another host")
	}
	resp, err := hc.Get(srv.URL + "/here")
	if err != nil {
		t.Fatalf("same-host redirect: %v", err)
	}
	resp.Body.Close()
}

// CheckRedirect allows an upgrade to https on the same host, never a
// downgrade or another host.
func TestCheckRedirectSchemes(t *testing.T) {
	mk := func(u string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cases := []struct {
		from, to string
		ok       bool
	}{
		{"http://drop.example/x", "https://drop.example/x", true},
		{"https://drop.example/x", "http://drop.example/x", false},
		{"https://drop.example/x", "https://DROP.example/y", true},
		{"https://drop.example/x", "https://evil.example/x", false},
	}
	for _, c := range cases {
		err := CheckRedirect(mk(c.to), []*http.Request{mk(c.from)})
		if (err == nil) != c.ok {
			t.Errorf("%s -> %s: err %v, want ok=%v", c.from, c.to, err, c.ok)
		}
	}
}
