package gphotosmobile

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"testing"

	"github.com/rclone/rclone/fs"
)

func TestVaultWrapUnwrapRoundTrip(t *testing.T) {
	payload := make([]byte, 512*1024+137) // ~512 KB binary payload
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}

	wrapped, err := wrapReaderToVaultMP4(bytes.NewReader(payload), "Quarterly_Report.docx")
	if err != nil {
		t.Fatalf("wrapReaderToVaultMP4 failed: %v", err)
	}
	defer wrapped.Cleanup()

	if wrapped.remoteName != "Quarterly_Report.docx.ghvault.mp4" {
		t.Fatalf("unexpected remoteName: %q", wrapped.remoteName)
	}
	if wrapped.rawSize != int64(len(payload)) {
		t.Fatalf("rawSize mismatch: got %d want %d", wrapped.rawSize, len(payload))
	}
	if wrapped.mp4Size <= wrapped.rawSize {
		t.Fatalf("mp4Size (%d) should exceed rawSize (%d)", wrapped.mp4Size, wrapped.rawSize)
	}

	unwrapped, err := unwrapVaultMP4(wrapped.mp4File)
	if err != nil {
		t.Fatalf("unwrapVaultMP4 failed: %v", err)
	}
	if unwrapped.meta.Name != "Quarterly_Report.docx" {
		t.Fatalf("meta.Name mismatch: %q", unwrapped.meta.Name)
	}
	if unwrapped.meta.Size != int64(len(payload)) {
		t.Fatalf("meta.Size mismatch: %d", unwrapped.meta.Size)
	}

	// Test full read + RangeOption + RangeSeek via vaultFileReader
	reader, err := newVaultFileReader(unwrapped)
	if err != nil {
		t.Fatalf("newVaultFileReader: %v", err)
	}
	defer func() { _ = reader.Close() }()

	gotAll, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(gotAll, payload) {
		t.Fatalf("unwrapped bytes do not match original payload")
	}

	// Test seeking back and reading a slice
	pos, err := reader.RangeSeek(context.Background(), 1000, io.SeekStart, 256)
	if err != nil || pos != 1000 {
		t.Fatalf("RangeSeek failed: pos=%d err=%v", pos, err)
	}
	slice, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll after seek: %v", err)
	}
	if !bytes.Equal(slice, payload[1000:1256]) {
		t.Fatalf("seeked slice mismatch")
	}

	// Verify temp file removed on Close
	outPath := reader.path
	if err := reader.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp unwrapped file %s to be deleted on Close", outPath)
	}
}

func TestVaultFilenameAndCaptionHelpers(t *testing.T) {
	if !shouldWrapAsVault("report.docx") || !shouldWrapAsVault("slides.pptx") || !shouldWrapAsVault("archive.zip") || !shouldWrapAsVault("README") {
		t.Fatalf("expected non-media files to wrap")
	}
	if shouldWrapAsVault("photo.jpg") || shouldWrapAsVault("video.mp4") || shouldWrapAsVault("already.pdf.ghvault.mp4") {
		t.Fatalf("expected native media and already-wrapped files not to wrap")
	}
	if got := originalVaultFileName("report.docx.ghvault.mp4"); got != "report.docx" {
		t.Fatalf("originalVaultFileName got %q", got)
	}

	cap1 := setVaultSizeInCaption(`{paths:["/Work"]}`, 42019)
	if sz := parseVaultSizeFromCaption(cap1); sz != 42019 {
		t.Fatalf("parseVaultSizeFromCaption got %d from %q", sz, cap1)
	}
	cap2 := setVaultSizeInCaption(cap1, 99999)
	if sz := parseVaultSizeFromCaption(cap2); sz != 99999 {
		t.Fatalf("updated parseVaultSizeFromCaption got %d from %q", sz, cap2)
	}

	// RangeOption test
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	wrapped, err := wrapReaderToVaultMP4(bytes.NewReader(payload), "test.txt")
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}
	defer wrapped.Cleanup()
	unwrapped, err := unwrapVaultMP4(wrapped.mp4File)
	if err != nil {
		t.Fatalf("unwrap: %v", err)
	}
	r, err := newVaultFileReader(unwrapped, &fs.RangeOption{Start: 10, End: 15})
	if err != nil {
		t.Fatalf("newVaultFileReader range: %v", err)
	}
	defer func() { _ = r.Close() }()
	got, _ := io.ReadAll(r)
	if string(got) != "abcdef" {
		t.Fatalf("RangeOption read got %q want %q", string(got), "abcdef")
	}
}
