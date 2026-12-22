package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// copyFixture copies a golden Wasm to dst, creating its directories.
func copyFixture(t *testing.T, name, dst string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "wasm", name)) // #nosec G304 -- fixed test fixture names
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil { // #nosec G703 -- dst is under t.TempDir()
		t.Fatal(err)
	}
	return dst
}

// workspace lays out a contract workspace:
//
//	ws/a/b/c/legacy.wasm              depth 3
//	ws/a/partial.wasm                 depth 1
//	ws/full.wasm                      depth 0
//	ws/README.md, ws/a/b/lib.rs       not Wasm, skipped
//
// listed in the lexical order a walk visits them.
func workspace(t *testing.T) (root string, full, partial, legacy string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "ws")
	full = copyFixture(t, "token_full_sep.wasm", filepath.Join(root, "full.wasm"))
	partial = copyFixture(t, "token_partial.wasm", filepath.Join(root, "a", "partial.wasm"))
	legacy = copyFixture(t, "token_full_legacy.wasm", filepath.Join(root, "a", "b", "c", "legacy.wasm"))
	for _, p := range []string{filepath.Join(root, "README.md"), filepath.Join(root, "a", "b", "lib.rs")} {
		if err := os.WriteFile(p, []byte("not wasm"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, full, partial, legacy
}

// ndjsonLines decodes stdout as NDJSON, failing on any line that is not
// exactly one JSON object.
func ndjsonLines(t *testing.T, stdout string) []inspectResult {
	t.Helper()
	var out []inspectResult
	sc := bufio.NewScanner(strings.NewReader(stdout))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		line := sc.Bytes()
		if !json.Valid(line) || !bytes.HasPrefix(line, []byte("{")) {
			t.Fatalf("not one JSON object per line: %q", line)
		}
		var r inspectResult
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func paths(rs []inspectResult) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Path)
	}
	return out
}

func fileHash(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) // #nosec G304 -- test-created file
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestInspectDirectoryWritesOneJSONObjectPerFile(t *testing.T) {
	root, full, partial, legacy := workspace(t)
	var out, errb bytes.Buffer
	if code := run([]string{"inspect", root, "--json"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	rs := ndjsonLines(t, out.String())
	// WalkDir visits entries in lexical order: "a" sorts before "full.wasm".
	if want := []string{legacy, partial, full}; !slices.Equal(paths(rs), want) {
		t.Fatalf("paths = %v, want %v in walk order", paths(rs), want)
	}
	for _, r := range rs {
		if r.Evidence == nil || r.Error != nil || r.RequiredMatch != nil {
			t.Fatalf("%s: want evidence only, got %+v", r.Path, r)
		}
		if r.Evidence.Hash != fileHash(t, r.Path) {
			t.Errorf("%s: wasm_hash %s is not the file's SHA-256", r.Path, r.Evidence.Hash)
		}
	}
}

func TestInspectMaxDepthBoundsTheWalk(t *testing.T) {
	root, full, partial, legacy := workspace(t)
	for _, tc := range []struct {
		depth string
		want  []string
	}{
		{"0", []string{full}},
		{"1", []string{partial, full}},
		{"2", []string{partial, full}},
		{"3", []string{legacy, partial, full}},
	} {
		t.Run("--max-depth "+tc.depth+" reaches "+strings.Join(tc.want, ","), func(t *testing.T) {
			var out, errb bytes.Buffer
			if code := run([]string{"inspect", "--ndjson", "--max-depth", tc.depth, root}, &out, &errb); code != exitOK {
				t.Fatalf("exit %d: %s", code, errb.String())
			}
			if got := paths(ndjsonLines(t, out.String())); !slices.Equal(got, tc.want) {
				t.Errorf("paths = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInspectRequireMatchFailsAndListsEveryFailingFile(t *testing.T) {
	root, full, partial, legacy := workspace(t)
	missing := filepath.Join(root, "absent.wasm")
	var out, errb bytes.Buffer
	// Paths between flags, and a missing file among them.
	code := run([]string{"inspect", root, "--require-match", "41", missing, "--json"}, &out, &errb)
	rs := ndjsonLines(t, out.String())
	if want := []string{legacy, partial, full, missing}; !slices.Equal(paths(rs), want) {
		t.Fatalf("paths = %v, want %v", paths(rs), want)
	}
	byPath := map[string]inspectResult{}
	for _, r := range rs {
		byPath[r.Path] = r
	}
	for _, p := range []string{full, legacy} {
		if rm := byPath[p].RequiredMatch; rm == nil || !rm.OK || rm.Status != "match" || rm.SEP != 41 {
			t.Errorf("%s: required_match = %+v, want SEP-41 match ok", p, rm)
		}
	}
	if rm := byPath[partial].RequiredMatch; rm == nil || rm.OK || rm.Status != "partial" {
		t.Errorf("%s: required_match = %+v, want partial, not ok", partial, rm)
	}
	if e := byPath[missing].Error; e == nil || e.Code != "bad_request" || byPath[missing].Evidence != nil {
		t.Fatalf("%s: want a bad_request error line, got %+v", missing, byPath[missing])
	}
	body := decodeError(t, errb.String())
	wantCode, wantExit := byPath[missing].Error.Code, catalogExits()[byPath[missing].Error.Code]
	if body.Error.Code != wantCode || code != wantExit {
		t.Errorf("error %q exit %d, want the unreadable file's %q exit %d", body.Error.Code, code, wantCode, wantExit)
	}
	for _, want := range []string{"2 of 4 files failed", partial + " (not_matched: SEP-41 is partial)", missing + " ("} {
		if !strings.Contains(body.Error.Message, want) {
			t.Errorf("error message lacks %q: %s", want, body.Error.Message)
		}
	}
	for _, ok := range []string{full, legacy} {
		if strings.Contains(body.Error.Message, ok+" (") {
			t.Errorf("error message lists passing file %s: %s", ok, body.Error.Message)
		}
	}
}

func TestInspectOnlyMismatchesFailAsNotMatched(t *testing.T) {
	root, _, partial, _ := workspace(t)
	var out, errb bytes.Buffer
	code := run([]string{"inspect", "--json", "--require-match", "41", root}, &out, &errb)
	body := decodeError(t, errb.String())
	if body.Error.Code != "not_matched" || code != catalogExits()["not_matched"] {
		t.Fatalf("got %q exit %d, want not_matched", body.Error.Code, code)
	}
	if !strings.Contains(body.Error.Message, "1 of 3 files failed: "+partial) {
		t.Errorf("message = %s", body.Error.Message)
	}
}

func TestInspectNDJSONForASingleFile(t *testing.T) {
	_, full, _, _ := workspace(t)
	var out, errb bytes.Buffer
	if code := run([]string{"inspect", full, "--ndjson"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if rs := ndjsonLines(t, out.String()); len(rs) != 1 || rs[0].Path != full || rs[0].Evidence == nil {
		t.Fatalf("want one NDJSON line for %s, got %q", full, out.String())
	}
}

func TestInspectSingleFileKeepsIndentedJSON(t *testing.T) {
	_, full, _, _ := workspace(t)
	var out, errb bytes.Buffer
	if code := run([]string{"inspect", full, "--json"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.HasPrefix(out.String(), "{\n  \"wasm_hash\"") {
		t.Fatalf("single-file --json changed shape: %.80q", out.String())
	}
}

func TestInspectSeveralFilesAsText(t *testing.T) {
	_, full, partial, _ := workspace(t)
	var out, errb bytes.Buffer
	code := run([]string{"inspect", full, partial, "--require-match", "41"}, &out, &errb)
	if code != catalogExits()["not_matched"] {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	text := out.String()
	for _, want := range []string{"local file " + full + ", not indexed", "\n\n", "local file " + partial + ", not indexed", "Required SEP-41: partial, not match"} {
		if !strings.Contains(text, want) {
			t.Errorf("stdout lacks %q:\n%s", want, text)
		}
	}
	if !strings.HasPrefix(errb.String(), "sep47idx inspect: 1 of 2 files failed: "+partial) {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestInspectDirectoryWithoutWasmIsBadRequest(t *testing.T) {
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := run([]string{"inspect", empty, "--json"}, &out, &errb)
	rs := ndjsonLines(t, out.String())
	if len(rs) != 1 || rs[0].Error == nil || rs[0].Error.Code != "bad_request" {
		t.Fatalf("want one bad_request line, got %q", out.String())
	}
	if body := decodeError(t, errb.String()); body.Error.Code != "bad_request" || code != exitError {
		t.Errorf("got %q exit %d", body.Error.Code, code)
	}
}

func TestInspectDoesNotFollowSymlinks(t *testing.T) {
	root, full, partial, legacy := workspace(t)
	outside := copyFixture(t, "not_token.wasm", filepath.Join(t.TempDir(), "outside", "x.wasm"))
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(root, "linkdir")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.wasm")); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"inspect", root, "--ndjson"}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if got, want := paths(ndjsonLines(t, out.String())), []string{legacy, partial, full}; !slices.Equal(got, want) {
		t.Errorf("paths = %v, want %v (links skipped)", got, want)
	}
}

func TestInspectWithoutPathsIsBadRequest(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"inspect", "--ndjson"}, &out, &errb)
	if body := decodeError(t, errb.String()); body.Error.Code != "bad_request" || code != exitError {
		t.Errorf("got %q exit %d", body.Error.Code, code)
	}
}
