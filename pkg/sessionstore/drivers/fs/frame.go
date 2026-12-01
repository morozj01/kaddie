package fs

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"

	"github.com/morozj01/kaddie/pkg/sessionstore"
)

const (
	frameHeaderBytes = 8 // payload length, then CRC-32C of the payload
	linePrefixBytes  = 4
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// lineRef locates one stored line: off is the file offset of its bytes, which
// are preceded by a 4-byte length.
type lineRef struct {
	off int64
	n   uint32
}

// encodeFrame builds one batch frame. Its payload is a line count followed by
// each line behind its length. refs gives the line offsets for a frame
// written at file offset base.
func encodeFrame(base int64, lines [][]byte) (frame []byte, refs []lineRef) {
	payload := 4
	for _, l := range lines {
		payload += linePrefixBytes + len(l)
	}
	frame = make([]byte, frameHeaderBytes+payload)
	body := frame[frameHeaderBytes:]
	binary.LittleEndian.PutUint32(body, uint32(len(lines)))
	pos := 4
	refs = make([]lineRef, len(lines))
	for i, l := range lines {
		binary.LittleEndian.PutUint32(body[pos:], uint32(len(l)))
		pos += linePrefixBytes
		refs[i] = lineRef{off: base + frameHeaderBytes + int64(pos), n: uint32(len(l))}
		pos += copy(body[pos:], l)
	}
	binary.LittleEndian.PutUint32(frame, uint32(payload))
	binary.LittleEndian.PutUint32(frame[4:], crc32.Checksum(body, crcTable))
	return frame, refs
}

// parsePayload validates a frame payload and returns its line locations for a
// payload starting at file offset base.
func parsePayload(base int64, payload []byte) ([]lineRef, bool) {
	if len(payload) < 4 {
		return nil, false
	}
	count := binary.LittleEndian.Uint32(payload)
	pos := 4
	var refs []lineRef
	for i := uint32(0); i < count; i++ {
		if len(payload)-pos < linePrefixBytes {
			return nil, false
		}
		n := binary.LittleEndian.Uint32(payload[pos:])
		pos += linePrefixBytes
		if uint64(n) > uint64(len(payload)-pos) {
			return nil, false
		}
		refs = append(refs, lineRef{off: base + int64(pos), n: n})
		pos += int(n)
	}
	return refs, pos == len(payload)
}

type recovered struct {
	lines []lineRef
	bytes int64
	size  int64
}

// recoverLog scans a transcript file and returns its committed lines. A torn
// tail, the partial or zero-filled remains of an append that crashed, is cut
// off, so the file ends at a frame boundary. A bad frame with intact data
// after it is corruption, not a torn tail, and is an error: nothing is cut.
func recoverLog(path string) (recovered, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return recovered{}, nil
	}
	if err != nil {
		return recovered{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return recovered{}, err
	}
	fileSize := fi.Size()
	br := bufio.NewReaderSize(f, 1<<20)

	var rec recovered
	var payload []byte
	pos := int64(0)
	for pos < fileSize {
		var hdr [frameHeaderBytes]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			break
		}
		plen := int64(binary.LittleEndian.Uint32(hdr[:]))
		end := pos + frameHeaderBytes + plen
		good := false
		if end <= fileSize {
			if int64(cap(payload)) < plen {
				payload = make([]byte, plen)
			}
			payload = payload[:plen]
			if _, err := io.ReadFull(br, payload); err != nil {
				return recovered{}, err
			}
			if crc32.Checksum(payload, crcTable) == binary.LittleEndian.Uint32(hdr[4:]) {
				if refs, ok := parsePayload(pos+frameHeaderBytes, payload); ok {
					for _, r := range refs {
						rec.bytes += int64(r.n)
					}
					rec.lines = append(rec.lines, refs...)
					good = true
				}
			}
		}
		if !good {
			if end < fileSize && !zeroFilled(br, hdr[:]) {
				return recovered{}, fmt.Errorf("%w: transcript %s at offset %d", sessionstore.ErrCorrupt, path, pos)
			}
			break
		}
		pos = end
	}
	rec.size = pos
	if pos < fileSize {
		if err := f.Truncate(pos); err != nil {
			return recovered{}, err
		}
		if err := f.Sync(); err != nil {
			return recovered{}, err
		}
	}
	return rec, nil
}

// zeroFilled reports whether a bad frame with a zero header is followed only
// by zeros, the fill some filesystems leave when a crash extends a file before
// its data lands.
func zeroFilled(br *bufio.Reader, hdr []byte) bool {
	if !bytes.Equal(hdr, make([]byte, len(hdr))) {
		return false
	}
	rest, err := io.ReadAll(br)
	return err == nil && !bytes.ContainsFunc(rest, func(r rune) bool { return r != 0 })
}
