// Package fs is the first-party filesystem driver for sessionstore.Store.
//
// Layout. A session id is opaque: its files are named by the hex SHA-256 of
// the id, in one of 256 shard directories named by the first two hex digits,
// so no id can escape the root and a directory stays small. Beside each
// transcript "<key>.log" sits its summary "<key>.sum", which also stores the
// id so ListSummaries can return it.
//
// Atomic append. A transcript is a sequence of frames, one per Append call:
// payload length, CRC-32C of the payload, then the lines. An append is one
// write of a whole frame at the committed end, then fsync. A crash leaves
// either no frame or a torn tail whose length or checksum cannot match; the
// next open of the session ignores it and truncates the file to the last whole
// frame, so an Append is stored entirely or not at all. This was chosen over
// temp file plus rename because rename rewrites the whole session on every
// append, which is quadratic for a 64 MiB session. A bad frame with intact
// data after it is corruption, and fails the session loudly instead of being
// cut off.
//
// Summaries are small and replaced whole, so they use temp file, fsync, rename
// and a directory fsync.
//
// Concurrency. Each session has a mutex covering its transcript and summary.
// An in-memory index of line offsets, rebuilt by scanning the transcript when
// the session is first touched, serves reads without parsing lines.
package fs

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/morozj01/kaddie/pkg/sessionstore"
)

const (
	// MaxLineBytes and MaxSessionBytes are the limits the driver declares.
	MaxLineBytes    = 1 << 20
	MaxSessionBytes = 96 << 20

	defaultPageLimit = 100
	maxPageLimit     = 200
	readChunkBytes   = 1 << 20
	tokenLen         = 2 * sha256.Size
)

// Points at which an Append can be interrupted, see Options.CrashHook.
const (
	PointBeforeWrite = "before-write"
	PointMidWrite    = "mid-write"
	PointAfterWrite  = "after-write"
	PointAfterSync   = "after-sync"
)

// CrashPoints lists every point passed to Options.CrashHook.
var CrashPoints = []string{PointBeforeWrite, PointMidWrite, PointAfterWrite, PointAfterSync}

// Options configures a Store.
type Options struct {
	// CrashHook, when set, is called at each point of an Append. Tests use it
	// to kill the process mid-append.
	CrashHook func(point string)
}

// Store is a sessionstore.Store on a directory.
type Store struct {
	root string
	opts Options

	mu       sync.Mutex
	sessions map[string]*session
	dirMu    sync.Mutex
}

var _ sessionstore.Store = (*Store)(nil)

type session struct {
	mu     sync.Mutex
	loaded bool
	gen    uint64
	lines  []lineRef
	bytes  int64
	size   int64
}

// Open returns a Store rooted at root, creating it if needed.
func Open(root string, opts Options) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	s := &Store{root: root, opts: opts, sessions: map[string]*session{}}
	if err := s.removeTempFiles(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) removeTempFiles() error {
	shards, err := os.ReadDir(s.root)
	if err != nil {
		return err
	}
	for _, sh := range shards {
		if !sh.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(s.root, sh.Name()))
		if err != nil {
			return err
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				if err := os.Remove(filepath.Join(s.root, sh.Name(), e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Store) Capabilities() sessionstore.Capabilities {
	return sessionstore.Capabilities{MaxLineBytes: MaxLineBytes, MaxSessionBytes: MaxSessionBytes}
}

func keyOf(id sessionstore.SessionID) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func (s *Store) dir(key string) string        { return filepath.Join(s.root, key[:2]) }
func (s *Store) logPath(key string) string    { return filepath.Join(s.dir(key), key+".log") }
func (s *Store) sumPath(key string) string    { return filepath.Join(s.dir(key), key+".sum") }
func (s *Store) sumTmpPath(key string) string { return filepath.Join(s.dir(key), key+".sum.tmp") }

func (s *Store) session(key string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[key]
	if sess == nil {
		sess = &session{}
		s.sessions[key] = sess
	}
	return sess
}

// load rebuilds the in-memory index of a session from its transcript. The
// caller holds sess.mu.
func (s *Store) load(key string, sess *session) error {
	if sess.loaded {
		return nil
	}
	rec, err := recoverLog(s.logPath(key))
	if err != nil {
		return err
	}
	sess.lines, sess.bytes, sess.size, sess.loaded = rec.lines, rec.bytes, rec.size, true
	return nil
}

// ensureDir creates the shard directory of key, making it durable.
func (s *Store) ensureDir(key string) error {
	s.dirMu.Lock()
	defer s.dirMu.Unlock()
	err := os.Mkdir(s.dir(key), 0o700)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(s.root)
}

func (s *Store) crash(point string) {
	if s.opts.CrashHook != nil {
		s.opts.CrashHook(point)
	}
}

func (s *Store) Append(ctx context.Context, id sessionstore.SessionID, expectedSeq uint64, lines [][]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := keyOf(id)
	sess := s.session(key)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if err := s.load(key, sess); err != nil {
		return err
	}
	if expectedSeq != uint64(len(sess.lines)) {
		return fmt.Errorf("%w: have %d, expected %d", sessionstore.ErrConflict, len(sess.lines), expectedSeq)
	}
	var added int64
	for _, l := range lines {
		if len(l) > MaxLineBytes {
			return fmt.Errorf("%w: %d bytes, limit %d", sessionstore.ErrLineTooLarge, len(l), MaxLineBytes)
		}
		added += int64(len(l))
	}
	if sess.bytes+added > MaxSessionBytes {
		return fmt.Errorf("%w: limit %d bytes", sessionstore.ErrSessionTooLarge, MaxSessionBytes)
	}
	if len(lines) == 0 {
		return nil
	}
	if err := s.appendFrame(key, sess, lines, added); err != nil {
		sess.loaded = false
		return err
	}
	return nil
}

func (s *Store) appendFrame(key string, sess *session, lines [][]byte, added int64) error {
	frame, refs := encodeFrame(sess.size, lines)
	if err := s.ensureDir(key); err != nil {
		return err
	}
	s.crash(PointBeforeWrite)
	f, err := os.OpenFile(s.logPath(key), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	half := len(frame) / 2
	if _, err := f.WriteAt(frame[:half], sess.size); err != nil {
		return err
	}
	s.crash(PointMidWrite)
	if _, err := f.WriteAt(frame[half:], sess.size+int64(half)); err != nil {
		return err
	}
	s.crash(PointAfterWrite)
	if err := f.Sync(); err != nil {
		return err
	}
	if sess.size == 0 {
		if err := syncDir(s.dir(key)); err != nil {
			return err
		}
	}
	s.crash(PointAfterSync)
	sess.lines = append(sess.lines, refs...)
	sess.bytes += added
	sess.size += int64(len(frame))
	return nil
}

func (s *Store) Read(ctx context.Context, id sessionstore.SessionID, fromSeq uint64) (sessionstore.LineIterator, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := keyOf(id)
	sess := s.session(key)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if err := s.load(key, sess); err != nil {
		return nil, err
	}
	it := &iterator{ctx: ctx, store: s, key: key, sess: sess, gen: sess.gen, end: uint64(len(sess.lines))}
	it.next = min(fromSeq, it.end)
	return it, nil
}

// iterator reads a snapshot of a session in chunks. It holds the session lock
// only while it reads a chunk, so a slow consumer never blocks writers.
type iterator struct {
	ctx   context.Context
	store *Store
	key   string
	sess  *session
	gen   uint64
	next  uint64
	end   uint64
	buf   [][]byte
	cur   []byte
	err   error
}

func (it *iterator) Next() bool {
	if it.err != nil {
		return false
	}
	if len(it.buf) == 0 {
		if it.next >= it.end {
			it.cur = nil
			return false
		}
		if it.err = it.fill(); it.err != nil {
			it.cur = nil
			return false
		}
	}
	it.cur, it.buf = it.buf[0], it.buf[1:]
	return true
}

func (it *iterator) fill() error {
	if err := it.ctx.Err(); err != nil {
		return err
	}
	it.sess.mu.Lock()
	defer it.sess.mu.Unlock()
	if it.sess.gen != it.gen {
		return fmt.Errorf("%w: session deleted during read", sessionstore.ErrNotFound)
	}
	refs := it.sess.lines[it.next:it.end]
	var total int64
	n := 0
	for n < len(refs) && (n == 0 || total < readChunkBytes) {
		total += int64(refs[n].n)
		n++
	}
	refs = refs[:n]
	start := refs[0].off - linePrefixBytes
	span := make([]byte, refs[n-1].off+int64(refs[n-1].n)-start)
	f, err := os.Open(it.store.logPath(it.key))
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.ReadAt(span, start); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	it.buf = make([][]byte, n)
	for i, r := range refs {
		rel := r.off - start
		it.buf[i] = span[rel : rel+int64(r.n) : rel+int64(r.n)]
	}
	it.next += uint64(n)
	return nil
}

func (it *iterator) Line() []byte { return it.cur }
func (it *iterator) Err() error   { return it.err }
func (it *iterator) Close() error { return nil }

func (s *Store) PutSummary(ctx context.Context, id sessionstore.SessionID, summary []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := keyOf(id)
	sess := s.session(key)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if err := s.ensureDir(key); err != nil {
		return err
	}
	rec := make([]byte, 4+len(id)+len(summary))
	binary.LittleEndian.PutUint32(rec, uint32(len(id)))
	copy(rec[4:], id)
	copy(rec[4+len(id):], summary)
	tmp := s.sumTmpPath(key)
	if err := writeFileSync(tmp, rec); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.sumPath(key)); err != nil {
		return err
	}
	return syncDir(s.dir(key))
}

func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func readSummaryFile(path string) (sessionstore.SessionID, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	if len(data) < 4 {
		return "", nil, fmt.Errorf("summary %s is corrupt", path)
	}
	n := uint64(binary.LittleEndian.Uint32(data))
	if n > uint64(len(data)-4) {
		return "", nil, fmt.Errorf("summary %s is corrupt", path)
	}
	return sessionstore.SessionID(data[4 : 4+n]), data[4+n:], nil
}

func (s *Store) GetSummary(ctx context.Context, id sessionstore.SessionID) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := keyOf(id)
	sess := s.session(key)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	_, summary, err := readSummaryFile(s.sumPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil, sessionstore.ErrNotFound
	}
	return summary, err
}

func (s *Store) Delete(ctx context.Context, id sessionstore.SessionID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := keyOf(id)
	sess := s.session(key)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	removed := false
	// The summary goes first: an interrupted Delete may leave a transcript no
	// summary lists, never a listed summary without its transcript.
	for _, p := range []string{s.sumPath(key), s.logPath(key)} {
		err := os.Remove(p)
		if err == nil {
			removed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	sess.gen++
	sess.loaded = false
	sess.lines, sess.bytes, sess.size = nil, 0, 0
	if removed {
		return syncDir(s.dir(key))
	}
	return nil
}

func validToken(t string) bool {
	if len(t) != tokenLen {
		return false
	}
	for _, c := range t {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ListSummaries pages through summaries ordered by the hash of their ids. The
// token is the key of the last item returned.
func (s *Store) ListSummaries(ctx context.Context, page sessionstore.PageRequest) (sessionstore.SummaryPage, error) {
	if page.Token != "" && !validToken(page.Token) {
		return sessionstore.SummaryPage{}, fmt.Errorf("invalid page token")
	}
	limit := page.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	limit = min(limit, maxPageLimit)

	var keys []string
	shards, err := os.ReadDir(s.root)
	if err != nil {
		return sessionstore.SummaryPage{}, err
	}
	sort.Slice(shards, func(i, j int) bool { return shards[i].Name() < shards[j].Name() })
	for _, sh := range shards {
		if !sh.IsDir() || len(sh.Name()) != 2 || (page.Token != "" && sh.Name() < page.Token[:2]) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(s.root, sh.Name()))
		if err != nil {
			return sessionstore.SummaryPage{}, err
		}
		for _, e := range entries {
			key, ok := strings.CutSuffix(e.Name(), ".sum")
			if ok && validToken(key) && key > page.Token {
				keys = append(keys, key)
			}
		}
		if len(keys) > limit {
			break
		}
	}
	var out sessionstore.SummaryPage
	if len(keys) > limit {
		keys = keys[:limit]
		out.NextToken = keys[limit-1]
	}
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return sessionstore.SummaryPage{}, err
		}
		item, ok, err := s.listItem(key)
		if err != nil {
			return sessionstore.SummaryPage{}, err
		}
		if ok {
			out.Items = append(out.Items, item)
		}
	}
	return out, nil
}

func (s *Store) listItem(key string) (sessionstore.SummaryItem, bool, error) {
	sess := s.session(key)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	id, summary, err := readSummaryFile(s.sumPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return sessionstore.SummaryItem{}, false, nil
	}
	if err != nil {
		return sessionstore.SummaryItem{}, false, err
	}
	return sessionstore.SummaryItem{ID: id, Summary: summary}, true, nil
}
