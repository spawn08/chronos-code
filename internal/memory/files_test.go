package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryDirsLayout(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	user, proj := MemoryDirs(home, "", project)
	if user != filepath.Join(home, "memory", "user") || filepath.Dir(proj) != filepath.Join(home, "memory", "projects") ||
		!strings.HasPrefix(filepath.Base(proj), filepath.Base(project)+"-") {
		t.Fatalf("unexpected layout %s %s", user, proj)
	}
	if _, other := MemoryDirs(home, "", t.TempDir()); other == proj {
		t.Fatal("projects share notes")
	}
	tenantUser, tenantProj := MemoryDirs(home, "tenant\x00alice", project)
	if tenantUser == user || tenantProj == proj || !strings.Contains(tenantUser, filepath.Join("memory", "tenants")) {
		t.Fatal("tenant notes not separated")
	}
	if _, none := MemoryDirs(home, "", ""); none != "" {
		t.Fatal("project dir without a project")
	}
}

func TestMemoryFilesBackupsAndListing(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i, text := range []string{"- one", "- two", "- three"} {
		if _, err := WriteMemoryFile(dir, "", text, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if _, text, _ := ReadMemoryFile(dir, ""); text != "- three\n" {
		t.Fatalf("current %q", text)
	}
	for n, want := range map[int]string{1: "- two\n", 2: "- one\n"} {
		if _, text, err := ReadMemoryVersion(dir, "MEMORY.md", n); err != nil || text != want {
			t.Fatalf("version %d: %q %v", n, text, err)
		}
	}
	if _, _, err := ReadMemoryVersion(dir, "MEMORY.md", 3); err == nil {
		t.Fatal("version past the oldest")
	}
	BackUpMemory(dir, now.Add(time.Hour)) // unchanged: no new backup
	if _, _, err := ReadMemoryVersion(dir, "MEMORY.md", 3); err == nil {
		t.Fatal("unchanged file backed up again")
	}
	for i := range memoryBackupsKept + 5 {
		if _, err := WriteMemoryFile(dir, "", strings.Repeat("x", i+1), now.Add(time.Duration(10+i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if kept := memoryVersions(filepath.Join(dir, memoryBackups), MemoryIndex); len(kept) != memoryBackupsKept {
		t.Fatalf("kept %d backups", len(kept))
	}
	if _, err := WriteMemoryFile(dir, "deploy.md", "# Deploy steps\n- run make release", now); err != nil {
		t.Fatal(err)
	}
	block := MemoryNotes(dir, "project_memory", true, now)
	if !strings.Contains(block, "deploy.md (") || !strings.Contains(block, ": Deploy steps") {
		t.Fatalf("detail file not listed: %s", block)
	}
	if _, err := WriteMemoryFile(dir, "", "- see deploy.md for releases", now); err != nil {
		t.Fatal(err)
	}
	if block := MemoryNotes(dir, "project_memory", true, now); strings.Contains(block, "Other files") {
		t.Fatal("named file listed again")
	}
	if _, err := WriteMemoryFile(dir, "deploy.md", "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "deploy.md")); !os.IsNotExist(err) {
		t.Fatal("empty text did not delete the file")
	}
}

func TestMemoryFilesRejectUnsafeInput(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../x.md", ".backups", "a/b.md", `a\b.md`, "..", ".hidden"} {
		if _, err := WriteMemoryFile(dir, name, "x", time.Now()); err == nil {
			t.Fatalf("accepted name %q", name)
		}
	}
	for _, text := range []string{"api_key: abc123", "-----BEGIN RSA PRIVATE KEY", "nul\x00", "bidi\u202e", strings.Repeat("x", MaxMemoryFileBytes+1)} {
		if _, err := WriteMemoryFile(dir, "", text, time.Now()); err == nil {
			t.Fatalf("accepted text %.20q", text)
		}
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "target"), filepath.Join(dir, "link.md")); err == nil {
		if _, err := WriteMemoryFile(dir, "link.md", "x", time.Now()); err == nil {
			t.Fatal("wrote through a symlink")
		}
	}
}

func TestMemoryNotesLongFile(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("- a fact worth keeping for later\n", 250)
	if _, err := WriteMemoryFile(dir, "", long, time.Now()); err != nil {
		t.Fatal(err)
	}
	writable := MemoryNotes(dir, "user_memory", true, time.Now())
	if !strings.Contains(writable, "the rest is only in the file") || !strings.Contains(writable, "tidy it") || len([]rune(writable)) > memoryShowChars+1500 {
		t.Fatalf("long notes not bounded: %d", len(writable))
	}
	if strings.Contains(MemoryNotes(dir, "user_memory", false, time.Now()), "tidy it") {
		t.Fatal("tidy request in a read-only session")
	}
	empty := MemoryContext(filepath.Join(t.TempDir(), "u"), "", true, time.Now())
	if !strings.Contains(empty, "(empty)") || !strings.HasPrefix(empty, "<memory>\n"+MemoryGuidance) {
		t.Fatalf("empty notes: %s", empty)
	}
}
