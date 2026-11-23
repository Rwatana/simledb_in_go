package file

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rwatana/simledb_in_go/internal/storage"
)

func TestNewManagerCreatesDatabaseDirectory(t *testing.T) {
	t.Parallel()

	directory := filepath.Join(t.TempDir(), "database")
	manager, err := NewManager(directory, 32)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}

	info, err := os.Stat(directory)
	if err != nil {
		t.Fatalf("Stat(%q) error = %v", directory, err)
	}
	if !info.IsDir() {
		t.Errorf("database path is not a directory")
	}
	if got, want := manager.BlockSize(), 32; got != want {
		t.Errorf("BlockSize() = %d, want %d", got, want)
	}

	for _, blockSize := range []int{0, -1} {
		if _, err := NewManager(filepath.Join(t.TempDir(), "invalid"), blockSize); err == nil {
			t.Errorf("NewManager() with block size %d error = nil, want an invalid size error", blockSize)
		}
	}
}

func TestManagerWritesAndReadsBlocks(t *testing.T) {
	t.Parallel()

	const blockSize = 32
	directory := filepath.Join(t.TempDir(), "database")
	manager := newManager(t, directory, blockSize)

	page0 := newStoragePage(t, blockSize)
	if err := page0.SetInt(0, 42); err != nil {
		t.Fatalf("page0.SetInt() error = %v", err)
	}
	if err := page0.SetBytes(8, []byte("first")); err != nil {
		t.Fatalf("page0.SetBytes() error = %v", err)
	}

	page2 := newStoragePage(t, blockSize)
	if err := page2.SetInt(0, -7); err != nil {
		t.Fatalf("page2.SetInt() error = %v", err)
	}
	if err := page2.SetBytes(8, []byte{0xde, 0xad, 0xbe, 0xef}); err != nil {
		t.Fatalf("page2.SetBytes() error = %v", err)
	}

	block0 := storage.NewBlockID("student.tbl", 0)
	block2 := storage.NewBlockID("student.tbl", 2)
	if err := manager.Write(block0, page0); err != nil {
		t.Fatalf("Write(%v) error = %v", block0, err)
	}
	if err := manager.Write(block2, page2); err != nil {
		t.Fatalf("Write(%v) error = %v", block2, err)
	}

	read0, err := manager.Read(block0)
	if err != nil {
		t.Fatalf("Read(%v) error = %v", block0, err)
	}
	read2, err := manager.Read(block2)
	if err != nil {
		t.Fatalf("Read(%v) error = %v", block2, err)
	}
	if !bytes.Equal(read0.Snapshot(), page0.Snapshot()) {
		t.Errorf("Read(%v) snapshot differs from written page", block0)
	}
	if !bytes.Equal(read2.Snapshot(), page2.Snapshot()) {
		t.Errorf("Read(%v) snapshot differs from written page", block2)
	}

	raw, err := os.ReadFile(filepath.Join(directory, "student.tbl"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if got, want := len(raw), 3*blockSize; got != want {
		t.Fatalf("file length = %d, want %d", got, want)
	}
	if !bytes.Equal(raw[:blockSize], page0.Snapshot()) {
		t.Errorf("block 0 disk bytes differ from page 0")
	}
	if !bytes.Equal(raw[2*blockSize:3*blockSize], page2.Snapshot()) {
		t.Errorf("block 2 does not start at byte offset %d", 2*blockSize)
	}

	if err := read2.SetInt(0, 99); err != nil {
		t.Fatalf("read2.SetInt() error = %v", err)
	}
	original, err := page2.GetInt(0)
	if err != nil {
		t.Fatalf("page2.GetInt() error = %v", err)
	}
	if original != -7 {
		t.Errorf("written Page aliases read Page: original value = %d, want -7", original)
	}
}

func TestManagerRejectsInvalidBlockAccess(t *testing.T) {
	t.Parallel()

	const blockSize = 16
	directory := filepath.Join(t.TempDir(), "database")
	manager := newManager(t, directory, blockSize)
	page := newStoragePage(t, blockSize)

	negative := storage.NewBlockID("student.tbl", -1)
	if err := manager.Write(negative, page); err == nil {
		t.Error("Write() negative block error = nil, want an invalid block error")
	}
	if _, err := manager.Read(negative); err == nil {
		t.Error("Read() negative block error = nil, want an invalid block error")
	}
	if err := manager.Write(storage.NewBlockID("student.tbl", 0), nil); err == nil {
		t.Error("Write() with nil Page error = nil, want an error")
	}
	if err := manager.Write(storage.NewBlockID("student.tbl", 0), nil); err == nil {
		t.Error("Write() with nil Page error = nil, want an error")
	}

	wrongSize := newStoragePage(t, blockSize-1)
	if err := manager.Write(storage.NewBlockID("student.tbl", 0), wrongSize); err == nil {
		t.Error("Write() wrong Page capacity error = nil, want a size mismatch error")
	}
	if err := manager.Write(storage.NewBlockID("../escape.tbl", 0), page); err == nil {
		t.Error("Write() path traversal error = nil, want an invalid file name error")
	}

	if _, err := manager.Read(storage.NewBlockID("missing.tbl", 0)); err == nil {
		t.Error("Read() missing file error = nil, want an I/O error")
	}

	if err := os.WriteFile(filepath.Join(directory, "short.tbl"), make([]byte, blockSize-1), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := manager.Read(storage.NewBlockID("short.tbl", 0)); err == nil {
		t.Error("Read() short block error = nil, want a short read error")
	}

	overflow := storage.NewBlockID("student.tbl", math.MaxInt)
	if _, err := manager.Read(overflow); err == nil {
		t.Error("Read() offset overflow error = nil, want an overflow error")
	}
}

func TestManagerLengthReportsCompleteBlocks(t *testing.T) {
	t.Parallel()

	const blockSize = 16
	directory := filepath.Join(t.TempDir(), "database")
	manager := newManager(t, directory, blockSize)
	if got, err := manager.Length("missing.tbl"); err != nil || got != 0 {
		t.Fatalf("Length() for missing file = (%d, %v), want (0, nil)", got, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "student.tbl"), make([]byte, 3*blockSize), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if got, err := manager.Length("student.tbl"); err != nil || got != 3 {
		t.Fatalf("Length() = (%d, %v), want (3, nil)", got, err)
	}
	if _, err := manager.Length("../escape.tbl"); err == nil {
		t.Fatal("Length() path traversal error = nil, want an invalid file name error")
	}
}

func TestManagerLengthRejectsInvalidSizesAndStatFailures(t *testing.T) {
	boom := errors.New("injected stat failure")
	manager := &Manager{directory: "/database", blockSize: 4, ops: testFileOperations{statErr: boom}}
	if _, err := manager.Length("data"); !errors.Is(err, boom) {
		t.Fatalf("Length() error = %v, want wrapped stat failure", err)
	}
	manager.ops = testFileOperations{statInfo: testFileInfo{size: 5}}
	if _, err := manager.Length("data"); err == nil {
		t.Fatal("Length() for partial block file error = nil, want corruption error")
	}
}

func TestManagerAppendsZeroFilledBlocks(t *testing.T) {
	t.Parallel()

	const blockSize = 16
	manager := newManager(t, filepath.Join(t.TempDir(), "database"), blockSize)
	const fileName = "student.tbl"
	for wantNumber := 0; wantNumber < 3; wantNumber++ {
		block, err := manager.Append(fileName)
		if err != nil {
			t.Fatalf("Append() block %d error = %v", wantNumber, err)
		}
		if want, got := storage.NewBlockID(fileName, wantNumber), block; got != want {
			t.Fatalf("Append() block = %v, want %v", got, want)
		}
		page, err := manager.Read(block)
		if err != nil {
			t.Fatalf("Read(%v) error = %v", block, err)
		}
		if got, want := page.Snapshot(), make([]byte, blockSize); !bytes.Equal(got, want) {
			t.Errorf("Read(%v) = %v, want zero-filled block", block, got)
		}
		if got, err := manager.Length(fileName); err != nil || got != wantNumber+1 {
			t.Fatalf("Length() after append = (%d, %v), want (%d, nil)", got, err, wantNumber+1)
		}
	}
}

func TestManagerAppendRejectsPartialBlockFile(t *testing.T) {
	t.Parallel()

	const blockSize = 16
	directory := filepath.Join(t.TempDir(), "database")
	manager := newManager(t, directory, blockSize)
	path := filepath.Join(directory, "partial.tbl")
	if err := os.WriteFile(path, make([]byte, blockSize+1), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := manager.Append("partial.tbl"); err == nil {
		t.Fatal("Append() partial block error = nil, want corruption error")
	}
	if _, err := manager.Append("../escape.tbl"); err == nil {
		t.Fatal("Append() path traversal error = nil, want invalid file name error")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if got, want := info.Size(), int64(blockSize+1); got != want {
		t.Errorf("file size after rejected append = %d, want %d", got, want)
	}
}

func TestManagerAppendWrapsFilesystemFailures(t *testing.T) {
	boom := errors.New("injected filesystem failure")
	tests := []struct {
		name string
		ops  testFileOperations
	}{
		{name: "open", ops: testFileOperations{openFileErr: boom}},
		{name: "stat", ops: testFileOperations{writeHandle: &fakeBlockFile{statErr: boom}}},
		{name: "partial size", ops: testFileOperations{writeHandle: &fakeBlockFile{statInfo: testFileInfo{size: 1}}}},
		{name: "write", ops: testFileOperations{writeHandle: &fakeBlockFile{statInfo: testFileInfo{}, writeErr: boom}}},
		{name: "sync", ops: testFileOperations{writeHandle: &fakeBlockFile{statInfo: testFileInfo{}, syncErr: boom}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager := &Manager{directory: "/database", blockSize: 4, ops: tt.ops}
			_, err := manager.Append("data")
			if err == nil {
				t.Fatal("Append() error = nil, want filesystem failure")
			}
			if tt.name != "partial size" && !errors.Is(err, boom) {
				t.Errorf("Append() error = %v, want wrapped filesystem failure", err)
			}
		})
	}
}

func newManager(t *testing.T, directory string, blockSize int) *Manager {
	t.Helper()

	manager, err := NewManager(directory, blockSize)
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return manager
}

func newStoragePage(t *testing.T, capacity int) *storage.Page {
	t.Helper()

	page, err := storage.NewPage(capacity)
	if err != nil {
		t.Fatalf("NewPage() error = %v", err)
	}
	return page
}

func TestManagerReadWrapsOpenAndReadFailures(t *testing.T) {
	openErr := errors.New("open failure")
	manager := &Manager{
		directory: "/database",
		blockSize: 4,
		ops:       testFileOperations{openErr: openErr},
	}
	_, err := manager.Read(storage.NewBlockID("student.tbl", 0))
	if !errors.Is(err, openErr) {
		t.Fatalf("Read() error = %v, want wrapped open failure", err)
	}

	readErr := io.ErrUnexpectedEOF
	manager.ops = testFileOperations{readHandle: &fakeBlockFile{readCount: 2, readErr: readErr}}
	_, err = manager.Read(storage.NewBlockID("student.tbl", 0))
	if !errors.Is(err, readErr) {
		t.Fatalf("Read() error = %v, want wrapped read failure", err)
	}
	if err == nil || !strings.Contains(err.Error(), "read 2 of 4 bytes") {
		t.Errorf("Read() error = %v, want short-read context", err)
	}
}

func TestManagerWriteWrapsOpenWriteAndSyncFailures(t *testing.T) {
	page, err := storage.NewPage(4)
	if err != nil {
		t.Fatalf("NewPage() error = %v", err)
	}
	block := storage.NewBlockID("student.tbl", 0)

	openErr := errors.New("open failure")
	manager := &Manager{
		directory: "/database",
		blockSize: 4,
		ops:       testFileOperations{openFileErr: openErr},
	}
	if err := manager.Write(block, page); !errors.Is(err, openErr) {
		t.Fatalf("Write() error = %v, want wrapped open failure", err)
	}

	writeErr := io.ErrShortWrite
	manager.ops = testFileOperations{writeHandle: &fakeBlockFile{writeCount: 2, writeErr: writeErr}}
	if err := manager.Write(block, page); !errors.Is(err, writeErr) {
		t.Fatalf("Write() error = %v, want wrapped write failure", err)
	}

	syncErr := errors.New("sync failure")
	manager.ops = testFileOperations{writeHandle: &fakeBlockFile{writeCount: page.Capacity(), syncErr: syncErr}}
	if err := manager.Write(block, page); !errors.Is(err, syncErr) {
		t.Fatalf("Write() error = %v, want wrapped sync failure", err)
	}
}

func TestBlocksForSizeRejectsLimitOverflow(t *testing.T) {
	manager := &Manager{blockSize: 1}

	if _, err := manager.blocksForSizeWithLimit("data", 3, 2); err == nil {
		t.Fatal("blocksForSizeWithLimit() error = nil, want platform-limit error")
	}
}

type testFileOperations struct {
	statInfo    os.FileInfo
	statErr     error
	openErr     error
	openFileErr error
	readHandle  fileHandle
	writeHandle fileHandle
}

func (f testFileOperations) Stat(string) (os.FileInfo, error) { return f.statInfo, f.statErr }
func (f testFileOperations) Open(string) (fileHandle, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return f.readHandle, nil
}
func (f testFileOperations) OpenFile(string, int, os.FileMode) (fileHandle, error) {
	if f.openFileErr != nil {
		return nil, f.openFileErr
	}
	return f.writeHandle, nil
}

type fakeBlockFile struct {
	statInfo   os.FileInfo
	statErr    error
	readCount  int
	readErr    error
	writeCount int
	writeErr   error
	syncErr    error
}

func (f *fakeBlockFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	if f.statInfo == nil {
		return testFileInfo{}, nil
	}
	return f.statInfo, nil
}
func (f *fakeBlockFile) ReadAt(p []byte, _ int64) (int, error) {
	for i := range p {
		p[i] = byte(i)
	}
	return f.readCount, f.readErr
}
func (f *fakeBlockFile) WriteAt([]byte, int64) (int, error) { return f.writeCount, f.writeErr }
func (f *fakeBlockFile) Sync() error                        { return f.syncErr }
func (f *fakeBlockFile) Close() error                       { return nil }

type testFileInfo struct{ size int64 }

func (info testFileInfo) Name() string  { return "data" }
func (info testFileInfo) Size() int64   { return info.size }
func (testFileInfo) Mode() fs.FileMode  { return 0o600 }
func (testFileInfo) ModTime() time.Time { return time.Time{} }
func (testFileInfo) IsDir() bool        { return false }
func (testFileInfo) Sys() any           { return nil }

func TestNewManagerRejectsInvalidDirectory(t *testing.T) {
	t.Parallel()

	if _, err := NewManager("", 16); err == nil {
		t.Fatal("NewManager(\"\", 16) error = nil, want an empty-directory error")
	}

	parentFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parentFile, []byte("file"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := NewManager(filepath.Join(parentFile, "database"), 16); err == nil {
		t.Fatal("NewManager() error = nil, want a directory-creation error")
	}
}
