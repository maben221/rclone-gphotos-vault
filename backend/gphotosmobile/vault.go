package gphotosmobile

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/rclone/rclone/fs"
)

//go:embed vault_carrier.mp4
var embeddedVaultCarrierMP4 []byte

const (
	vaultSuffix = ".ghvault.mp4"
)

var (
	vaultUUIDBytes    = []byte("GOTOHPVAULT00001") // 16 bytes
	vaultPayloadMagic = []byte("GHV1")             // 4 bytes
	vaultBoxTypeUUID  = []byte("uuid")             // 4 bytes
)

// vaultMetadata matches Gotohp Vault Android's Mp4VaultPackager.kt JSON schema byte-for-byte.
type vaultMetadata struct {
	Name   string `json:"name"`
	Mime   string `json:"mime"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

var nativeGooglePhotosExts = map[string]bool{
	// Photos
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true,
	".heic": true, ".heif": true, ".avif": true,
	".dng": true, ".raw": true, ".cr2": true, ".cr3": true, ".nef": true,
	".arw": true, ".orf": true, ".rw2": true, ".pef": true, ".srw": true,
	".bmp": true, ".tif": true, ".tiff": true,
	// Videos
	".mp4": true, ".mov": true, ".m4v": true, ".mkv": true, ".webm": true,
	".3gp": true, ".3g2": true, ".avi": true, ".mts": true, ".m2ts": true,
	".mpg": true, ".mpeg": true, ".wmv": true, ".asf": true, ".flv": true,
}

func isVaultFileName(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), vaultSuffix)
}

func originalVaultFileName(vaultName string) string {
	if isVaultFileName(vaultName) {
		orig := vaultName[:len(vaultName)-len(vaultSuffix)]
		if orig != "" {
			return orig
		}
	}
	return vaultName
}

func shouldWrapAsVault(fileName string) bool {
	if fileName == "" || isVaultFileName(fileName) {
		return false
	}
	ext := strings.ToLower(path.Ext(fileName))
	if ext == "" {
		return true
	}
	return !nativeGooglePhotosExts[ext]
}

func guessVaultMime(fileName string) string {
	ext := strings.ToLower(path.Ext(fileName))
	switch ext {
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".doc":
		return "application/msword"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".ppt":
		return "application/vnd.ms-powerpoint"
	case ".pdf":
		return "application/pdf"
	case ".zip":
		return "application/zip"
	case ".7z":
		return "application/x-7z-compressed"
	case ".rar":
		return "application/vnd.rar"
	case ".apk":
		return "application/vnd.android.package-archive"
	case ".txt", ".md", ".log", ".yaml", ".yml", ".toml", ".ini", ".cfg":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	return "application/octet-stream"
}

// parseVaultSizeFromCaption extracts {ghv_size:12345} from a Google Photos caption if present.
func parseVaultSizeFromCaption(caption string) int64 {
	const prefix = "{ghv_size:"
	idx := strings.Index(caption, prefix)
	if idx < 0 {
		return -1
	}
	rest := caption[idx+len(prefix):]
	end := strings.IndexByte(rest, '}')
	if end <= 0 {
		return -1
	}
	v, err := strconv.ParseInt(strings.TrimSpace(rest[:end]), 10, 64)
	if err != nil || v < 0 {
		return -1
	}
	return v
}

// setVaultSizeInCaption inserts or replaces {ghv_size:<size>} in a caption without disturbing {paths:[...]}.
func setVaultSizeInCaption(caption string, size int64) string {
	const prefix = "{ghv_size:"
	if idx := strings.Index(caption, prefix); idx >= 0 {
		if end := strings.IndexByte(caption[idx:], '}'); end >= 0 {
			caption = strings.TrimSpace(caption[:idx] + caption[idx+end+1:])
		}
	}
	tag := fmt.Sprintf("{ghv_size:%d}", size)
	if caption == "" {
		return tag
	}
	return caption + " " + tag
}

type wrappedVaultResult struct {
	mp4File    *os.File
	mp4Path    string
	mp4Size    int64
	mp4SHA1    []byte
	rawSize    int64
	rawSHA256  string
	remoteName string
}

func (w *wrappedVaultResult) Cleanup() {
	if w.mp4File != nil {
		_ = w.mp4File.Close()
		w.mp4File = nil
	}
	if w.mp4Path != "" {
		_ = os.Remove(w.mp4Path)
		w.mp4Path = ""
	}
}

// wrapReaderToVaultMP4 streams `in` into a valid H.264 MP4 with an appended ISO BMFF `uuid`
// box matching Gotohp Vault Android's exact GHV1 format, and computes the MP4's SHA-1 for upload.
func wrapReaderToVaultMP4(in io.Reader, originalName string) (*wrappedVaultResult, error) {
	rawTmp, err := os.CreateTemp("", "ghvault_raw_*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create raw temp file: %w", err)
	}
	rawPath := rawTmp.Name()
	defer func() {
		_ = rawTmp.Close()
		_ = os.Remove(rawPath)
	}()

	sha256Hash := sha256.New()
	rawWriter := bufio.NewWriterSize(rawTmp, 256*1024)
	rawSize, err := io.Copy(io.MultiWriter(rawWriter, sha256Hash), in)
	if err != nil {
		return nil, fmt.Errorf("buffer source file for vault wrap: %w", err)
	}
	if err := rawWriter.Flush(); err != nil {
		return nil, err
	}
	if _, err := rawTmp.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	rawSHA256Hex := hex.EncodeToString(sha256Hash.Sum(nil))
	meta := vaultMetadata{
		Name:   originalName,
		Mime:   guessVaultMime(originalName),
		Size:   rawSize,
		SHA256: rawSHA256Hex,
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return nil, fmt.Errorf("marshal vault metadata: %w", err)
	}
	if len(metaBytes) > 65535 {
		return nil, errors.New("vault metadata exceeds 65535 bytes")
	}

	mp4Tmp, err := os.CreateTemp("", "ghvault_pkg_*.mp4")
	if err != nil {
		return nil, fmt.Errorf("create vault mp4 temp file: %w", err)
	}
	mp4Path := mp4Tmp.Name()
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = mp4Tmp.Close()
			_ = os.Remove(mp4Path)
		}
	}()

	mp4SHA1 := sha1.New()
	bw := bufio.NewWriterSize(mp4Tmp, 256*1024)
	mw := io.MultiWriter(bw, mp4SHA1)

	// 1. Write embedded minimal H.264 carrier MP4
	if _, err := mw.Write(embeddedVaultCarrierMP4); err != nil {
		return nil, fmt.Errorf("write carrier mp4: %w", err)
	}

	// 2. Write ISO BMFF `uuid` box header
	payloadLen := int64(len(vaultUUIDBytes)) + int64(len(vaultPayloadMagic)) + 2 + int64(len(metaBytes)) + rawSize
	useLargeSize := (8 + payloadLen) > 0xFFFFFFFF
	var headerBuf bytes.Buffer
	if useLargeSize {
		totalBoxSize := uint64(16 + payloadLen)
		_ = binary.Write(&headerBuf, binary.BigEndian, uint32(1))
		headerBuf.Write(vaultBoxTypeUUID)
		_ = binary.Write(&headerBuf, binary.BigEndian, totalBoxSize)
	} else {
		totalBoxSize := uint32(8 + payloadLen)
		_ = binary.Write(&headerBuf, binary.BigEndian, totalBoxSize)
		headerBuf.Write(vaultBoxTypeUUID)
	}
	headerBuf.Write(vaultUUIDBytes)
	headerBuf.Write(vaultPayloadMagic)
	_ = binary.Write(&headerBuf, binary.BigEndian, uint16(len(metaBytes)))
	headerBuf.Write(metaBytes)

	if _, err := mw.Write(headerBuf.Bytes()); err != nil {
		return nil, fmt.Errorf("write vault uuid header: %w", err)
	}

	// 3. Stream raw payload bytes into `uuid` box
	if _, err := io.CopyBuffer(mw, rawTmp, make([]byte, 256*1024)); err != nil {
		return nil, fmt.Errorf("stream payload into vault mp4: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}

	stat, err := mp4Tmp.Stat()
	if err != nil {
		return nil, err
	}
	if _, err := mp4Tmp.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	cleanupOnErr = false
	return &wrappedVaultResult{
		mp4File:    mp4Tmp,
		mp4Path:    mp4Path,
		mp4Size:    stat.Size(),
		mp4SHA1:    mp4SHA1.Sum(nil),
		rawSize:    rawSize,
		rawSHA256:  rawSHA256Hex,
		remoteName: originalName + vaultSuffix,
	}, nil
}

type unwrappedVaultFile struct {
	file       *os.File
	path       string
	meta       vaultMetadata
	boxesFound []string
}

// unwrapVaultMP4 walks top-level ISO BMFF boxes in `mp4File`, extracts the GOTOHPVAULT00001
// `uuid` payload to a temporary file, and verifies SHA-256 byte-for-byte.
func unwrapVaultMP4(mp4File *os.File) (*unwrappedVaultFile, error) {
	stat, err := mp4File.Stat()
	if err != nil {
		return nil, err
	}
	fileLen := stat.Size()
	if _, err := mp4File.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	br := bufio.NewReaderSize(mp4File, 256*1024)
	var offset int64
	var boxesFound []string

	for offset+8 <= fileLen {
		var hdr [8]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			break
		}
		size32 := uint64(binary.BigEndian.Uint32(hdr[0:4]))
		boxType := string(hdr[4:8])

		var headerSize int64 = 8
		var boxSize int64
		switch size32 {
		case 0:
			boxSize = fileLen - offset
		case 1:
			if offset+16 > fileLen {
				return nil, fmt.Errorf("truncated 64-bit box header in vault MP4 (boxes: %s)", strings.Join(boxesFound, ", "))
			}
			var sz64 uint64
			if err := binary.Read(br, binary.BigEndian, &sz64); err != nil {
				return nil, err
			}
			headerSize = 16
			boxSize = int64(sz64)
		default:
			boxSize = int64(size32)
		}

		if boxSize < headerSize || offset+boxSize > fileLen {
			boxesFound = append(boxesFound, fmt.Sprintf("%s(invalid:%d)", boxType, boxSize))
			break
		}

		boxesFound = append(boxesFound, fmt.Sprintf("%s(%d)", boxType, boxSize))
		bodySize := boxSize - headerSize

		if boxType == "uuid" && bodySize >= 22 {
			var prefix [20]byte
			if _, err := io.ReadFull(br, prefix[:]); err != nil {
				return nil, err
			}
			if bytes.Equal(prefix[0:16], vaultUUIDBytes) && bytes.Equal(prefix[16:20], vaultPayloadMagic) {
				var metaLen uint16
				if err := binary.Read(br, binary.BigEndian, &metaLen); err != nil {
					return nil, err
				}
				metaBytes := make([]byte, metaLen)
				if _, err := io.ReadFull(br, metaBytes); err != nil {
					return nil, err
				}
				var meta vaultMetadata
				if err := json.Unmarshal(metaBytes, &meta); err != nil {
					return nil, fmt.Errorf("invalid vault metadata json: %w", err)
				}

				outTmp, err := os.CreateTemp("", "ghvault_out_*.tmp")
				if err != nil {
					return nil, fmt.Errorf("create unwrapped temp file: %w", err)
				}
				outPath := outTmp.Name()

				sha256Hash := sha256.New()
				bw := bufio.NewWriterSize(outTmp, 256*1024)
				written, err := io.CopyBuffer(io.MultiWriter(bw, sha256Hash), io.LimitReader(br, meta.Size), make([]byte, 256*1024))
				if err != nil {
					_ = outTmp.Close()
					_ = os.Remove(outPath)
					return nil, fmt.Errorf("extract vault payload: %w", err)
				}
				if err := bw.Flush(); err != nil {
					_ = outTmp.Close()
					_ = os.Remove(outPath)
					return nil, err
				}
				if written != meta.Size {
					_ = outTmp.Close()
					_ = os.Remove(outPath)
					return nil, fmt.Errorf("vault payload truncated: got %d bytes, expected %d", written, meta.Size)
				}

				actualSHA := hex.EncodeToString(sha256Hash.Sum(nil))
				if meta.SHA256 != "" && !strings.EqualFold(actualSHA, meta.SHA256) {
					_ = outTmp.Close()
					_ = os.Remove(outPath)
					return nil, fmt.Errorf("vault SHA-256 mismatch: expected %s, got %s", meta.SHA256, actualSHA)
				}

				if _, err := outTmp.Seek(0, io.SeekStart); err != nil {
					_ = outTmp.Close()
					_ = os.Remove(outPath)
					return nil, err
				}

				return &unwrappedVaultFile{
					file:       outTmp,
					path:       outPath,
					meta:       meta,
					boxesFound: boxesFound,
				}, nil
			}
			// Not our UUID; skip remaining body
			if _, err := io.CopyN(io.Discard, br, bodySize-20); err != nil {
				return nil, err
			}
		} else {
			if _, err := io.CopyN(io.Discard, br, bodySize); err != nil {
				return nil, err
			}
		}

		offset += boxSize
	}

	return nil, fmt.Errorf("no GOTOHPVAULT uuid payload found inside MP4 (boxes: %s)", strings.Join(boxesFound, ", "))
}

// vaultFileReader exposes an unwrapped temp file to rclone with full seeking & RangeOption support.
type vaultFileReader struct {
	file   *os.File
	path   string
	size   int64
	offset int64
	limit  int64 // -1 means until EOF
	closed bool
}

func newVaultFileReader(u *unwrappedVaultFile, options ...fs.OpenOption) (*vaultFileReader, error) {
	r := &vaultFileReader{
		file:  u.file,
		path:  u.path,
		size:  u.meta.Size,
		limit: -1,
	}

	var start int64
	var end int64 = -1
	for _, option := range options {
		switch opt := option.(type) {
		case *fs.RangeOption:
			if opt.Start >= 0 {
				start = opt.Start
			} else if opt.End >= 0 {
				start = r.size - opt.End
				if start < 0 {
					start = 0
				}
			}
			if opt.Start >= 0 && opt.End >= 0 {
				end = opt.End
			}
		case *fs.SeekOption:
			if opt.Offset >= 0 {
				start = opt.Offset
			}
		}
	}

	if start > r.size {
		start = r.size
	}
	r.offset = start
	if end >= start {
		length := end - start + 1
		if start+length > r.size {
			length = r.size - start
		}
		r.limit = length
	}
	return r, nil
}

func (r *vaultFileReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, errors.New("reader is closed")
	}
	if r.limit == 0 || r.offset >= r.size {
		return 0, io.EOF
	}
	toRead := int64(len(p))
	if r.limit > 0 && toRead > r.limit {
		toRead = r.limit
	}
	if r.offset+toRead > r.size {
		toRead = r.size - r.offset
	}
	n, err := r.file.ReadAt(p[:toRead], r.offset)
	if n > 0 {
		r.offset += int64(n)
		if r.limit > 0 {
			r.limit -= int64(n)
		}
	}
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

func (r *vaultFileReader) RangeSeek(ctx context.Context, offset int64, whence int, length int64) (int64, error) {
	var newPos int64
	switch whence {
	case io.SeekStart:
		newPos = offset
	case io.SeekCurrent:
		newPos = r.offset + offset
	case io.SeekEnd:
		newPos = r.size + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if newPos < 0 {
		return 0, errors.New("negative seek offset")
	}
	if newPos > r.size {
		newPos = r.size
	}
	r.offset = newPos
	r.limit = length
	return newPos, nil
}

func (r *vaultFileReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	err := r.file.Close()
	if r.path != "" {
		_ = os.Remove(r.path)
	}
	return err
}

var _ fs.RangeSeeker = (*vaultFileReader)(nil)

func openVaultObject(ctx context.Context, o *Object, options ...fs.OpenOption) (io.ReadCloser, error) {
	downloadURL, err := o.fs.api.GetDownloadURL(ctx, o.media.MediaKey)
	if err != nil {
		return nil, fmt.Errorf("failed to get vault download URL: %w", err)
	}
	body, err := o.fs.api.DownloadFile(ctx, downloadURL)
	if err != nil {
		return nil, fmt.Errorf("failed to download vault container: %w", err)
	}

	rawTmp, err := os.CreateTemp("", "ghvault_dl_*.mp4")
	if err != nil {
		_ = body.Close()
		return nil, fmt.Errorf("create vault download temp file: %w", err)
	}
	rawPath := rawTmp.Name()
	defer func() {
		_ = rawTmp.Close()
		_ = os.Remove(rawPath)
	}()

	bw := bufio.NewWriterSize(rawTmp, 256*1024)
	if _, err := io.CopyBuffer(bw, body, make([]byte, 256*1024)); err != nil {
		_ = body.Close()
		return nil, fmt.Errorf("download vault container stream: %w", err)
	}
	_ = body.Close()
	if err := bw.Flush(); err != nil {
		return nil, err
	}

	unwrapped, err := unwrapVaultMP4(rawTmp)
	if err != nil {
		return nil, fmt.Errorf("unwrap vault MP4 %q: %w", o.media.FileName, err)
	}

	// Persist exact unwrapped size into SQLite so subsequent Size()/ls calls are exact
	_ = o.fs.cache.SetVaultRealSize(o.media.MediaKey, unwrapped.meta.Size)

	return newVaultFileReader(unwrapped, options...)
}

