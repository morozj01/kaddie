package conformance

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/morozj01/kaddie/pkg/sessionstore"
	"github.com/morozj01/kaddie/pkg/sessionstore/grpcstore"
)

func atomicAppendUnderCrash(t *testing.T, h Harness) {
	for _, point := range h.CrashPoints {
		t.Run(point, func(t *testing.T) { crashAt(t, h, point) })
	}
}

// crashAt kills the driver at point in the middle of a batch append, restarts
// it on the same backend and requires the batch to be there entirely or not at
// all, with everything before it intact. It repeats on the surviving state.
func crashAt(t *testing.T, h Harness, point string) {
	const (
		rounds    = 2
		batchSize = 5
		batchLine = 100 << 10
	)
	b := h.NewBackend(t)
	id := sessionstore.SessionID("ses_crash")
	var want [][]byte
	extend := func(n, size int) [][]byte {
		batch := make([][]byte, n)
		for i := range batch {
			batch[i] = makeLine(id, uint64(len(want)+i+1), size)
		}
		return batch
	}

	inst := b.Start(t, "")
	t.Cleanup(inst.Stop)
	c := dial(t, inst)
	seed := extend(3, 4096)
	appendLines(t, c, id, 0, seed...)
	want = append(want, seed...)
	_ = c.Close()
	inst.Stop()

	for round := 0; round < rounds; round++ {
		crashing := b.Start(t, point)
		t.Cleanup(crashing.Stop)
		cc := dial(t, crashing)
		batch := extend(batchSize, batchLine)
		if err := cc.Append(ctx(t), id, uint64(len(want)), batch); err == nil {
			t.Fatalf("round %d: Append returned success although the driver should have died at %s", round, point)
		}
		select {
		case <-crashing.Exited:
		case <-time.After(30 * time.Second):
			t.Fatalf("round %d: driver still running after the %s crash point", round, point)
		}
		_ = cc.Close()
		crashing.Stop()

		inst := b.Start(t, "")
		t.Cleanup(inst.Stop)
		c := dial(t, inst)
		got := readAll(t, c, id, 0)
		stored := false
		switch len(got) {
		case len(want):
		case len(want) + batchSize:
			stored = true
		default:
			t.Fatalf("round %d at %s: %d lines after restart, want %d (batch absent) or %d (batch present): the append was torn",
				round, point, len(got), len(want), len(want)+batchSize)
		}
		t.Logf("round %d: crash at %s left the batch stored=%v", round, point, stored)
		if stored {
			if err := c.Append(ctx(t), id, uint64(len(want)), batch); !errors.Is(err, sessionstore.ErrConflict) {
				t.Fatalf("round %d: re-append of a stored batch = %v, want ErrConflict", round, err)
			}
		} else {
			appendLines(t, c, id, uint64(len(want)), batch...)
			got = readAll(t, c, id, 0)
		}
		want = append(want, batch...)
		assertLines(t, got, want)
		_ = c.Close()
		inst.Stop()
	}
}

func assertLines(t *testing.T, got, want [][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("read %d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("line %d differs from what was appended (%d bytes, want %d)", i+1, len(got[i]), len(want[i]))
		}
	}
}

// RunConcurrentAppends is the conflict case alone: writers racing with the same
// expectedSeq must produce exactly one success and ErrConflict for the rest,
// and the store must hold only the winner's lines.
func RunConcurrentAppends(t *testing.T, h Harness) {
	inst := h.NewBackend(t).Start(t, "")
	t.Cleanup(inst.Stop)
	clients := []*grpcstore.Client{dial(t, inst), dial(t, inst)}

	const rounds = 200
	for round := 0; round < rounds; round++ {
		id := sessionstore.SessionID(fmt.Sprintf("ses_race_%d", round))
		base := uint64(round % 3)
		for i := uint64(0); i < base; i++ {
			appendLines(t, clients[0], id, i, makeLine(id, i+1, 64))
		}
		writers := 2 + round%3
		errs := make([]error, writers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				batch := [][]byte{makeLine(id, base+1, 100+w), makeLine(id, base+2, 100+w)}
				errs[w] = clients[w%len(clients)].Append(ctx(t), id, base, batch)
			}()
		}
		close(start)
		wg.Wait()

		winner := -1
		for w, err := range errs {
			switch {
			case err == nil:
				if winner >= 0 {
					t.Fatalf("round %d: writers %d and %d both succeeded with expectedSeq %d", round, winner, w, base)
				}
				winner = w
			case !errors.Is(err, sessionstore.ErrConflict):
				t.Fatalf("round %d: writer %d: %v, want nil or ErrConflict", round, w, err)
			}
		}
		if winner < 0 {
			t.Fatalf("round %d: no writer succeeded", round)
		}
		got := readAll(t, clients[0], id, base)
		assertLines(t, got, [][]byte{makeLine(id, base+1, 100+winner), makeLine(id, base+2, 100+winner)})
		if n := len(readAll(t, clients[1], id, 0)); uint64(n) != base+2 {
			t.Fatalf("round %d: %d lines stored, want %d", round, n, base+2)
		}
	}
}

func orderedCompleteReads(t *testing.T, h Harness) {
	c := fresh(t, h)
	id := sessionstore.SessionID("ses_interleave")
	size := func(seq uint64) int { return 200 + int(seq*37%3000) }

	const batches = 150
	var acked atomic.Uint64
	var failed atomic.Bool
	done := make(chan struct{})
	var readers sync.WaitGroup
	for r := 0; r < 3; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for !failed.Load() {
				finished := false
				select {
				case <-done:
					finished = true
				default:
				}
				before := acked.Load()
				got, err := readAllErr(ctx(t), c, id, 0)
				if err != nil {
					failed.Store(true)
					t.Errorf("read: %v", err)
					return
				}
				if uint64(len(got)) < before {
					failed.Store(true)
					t.Errorf("read returned %d lines, but %d were acknowledged before it started", len(got), before)
					return
				}
				for i, line := range got {
					seq := uint64(i + 1)
					if !bytes.Equal(line, makeLine(id, seq, size(seq))) {
						failed.Store(true)
						t.Errorf("line %d is not the line appended at that seq", seq)
						return
					}
				}
				if finished {
					return
				}
			}
		}()
	}

	var seq uint64
	for b := 0; b < batches && !failed.Load(); b++ {
		n := 1 + b%5
		batch := make([][]byte, n)
		for i := range batch {
			batch[i] = makeLine(id, seq+uint64(i)+1, size(seq+uint64(i)+1))
		}
		if err := c.Append(ctx(t), id, seq, batch); err != nil {
			failed.Store(true)
			t.Errorf("append batch %d: %v", b, err)
			break
		}
		seq += uint64(n)
		acked.Store(seq)
	}
	close(done)
	readers.Wait()
	if t.Failed() {
		t.FailNow()
	}

	got := readAll(t, c, id, 0)
	if uint64(len(got)) != seq {
		t.Fatalf("final read has %d lines, want %d", len(got), seq)
	}
	tail := readAll(t, c, id, seq-7)
	assertLines(t, tail, got[seq-7:])
	if n := len(readAll(t, c, id, seq)); n != 0 {
		t.Fatalf("read after the last seq returned %d lines", n)
	}
	if n := len(readAll(t, c, id, seq+100)); n != 0 {
		t.Fatalf("read far past the last seq returned %d lines", n)
	}
}

func sizeLimits(t *testing.T, h Harness) {
	c := fresh(t, h)
	caps := c.Capabilities()
	if caps.MaxLineBytes < 512<<10 {
		t.Fatalf("MaxLineBytes = %d, the contract requires at least 512 KiB", caps.MaxLineBytes)
	}
	if caps.MaxSessionBytes < 64<<20 {
		t.Fatalf("MaxSessionBytes = %d, the contract requires at least 64 MiB", caps.MaxSessionBytes)
	}

	id := sessionstore.SessionID("ses_lines")
	max := int(caps.MaxLineBytes)
	atMax := makeLine(id, 1, max)
	appendLines(t, c, id, 0, atMax)
	appendLines(t, c, id, 1, makeLine(id, 2, 512<<10), makeLine(id, 3, 512<<10), makeLine(id, 4, 512<<10), makeLine(id, 5, 512<<10))

	tooBig := makeLine(id, 6, max+1)
	if err := c.Append(ctx(t), id, 5, [][]byte{tooBig}); !errors.Is(err, sessionstore.ErrLineTooLarge) {
		t.Fatalf("line of MaxLineBytes+1 = %v, want ErrLineTooLarge", err)
	}
	if err := c.Append(ctx(t), id, 5, [][]byte{makeLine(id, 6, 10), tooBig}); !errors.Is(err, sessionstore.ErrLineTooLarge) {
		t.Fatalf("batch holding an oversized line = %v, want ErrLineTooLarge", err)
	}
	got := readAll(t, c, id, 0)
	if len(got) != 5 || !bytes.Equal(got[0], atMax) {
		t.Fatalf("after rejected appends the session holds %d lines, want the 5 accepted ones intact", len(got))
	}

	if caps.MaxSessionBytes > 512<<20 {
		t.Logf("MaxSessionBytes is %d: skipping the fill-to-limit check", caps.MaxSessionBytes)
		return
	}
	full := sessionstore.SessionID("ses_full")
	var seq uint64
	var total int64
	line := func(n int) []byte { seq++; total += int64(n); return makeLine(full, seq, n) }
	for total+4*int64(max) <= caps.MaxSessionBytes {
		at := seq
		appendLines(t, c, full, at, line(max), line(max), line(max), line(max))
	}
	left := caps.MaxSessionBytes - total
	stored := seq
	over := [][]byte{makeLine(full, seq+1, int(left)), makeLine(full, seq+2, 1)}
	if err := c.Append(ctx(t), full, seq, over); !errors.Is(err, sessionstore.ErrSessionTooLarge) {
		t.Fatalf("batch crossing MaxSessionBytes = %v, want ErrSessionTooLarge", err)
	}
	if n := len(readAll(t, c, full, 0)); uint64(n) != stored {
		t.Fatalf("rejected batch left %d lines, want %d: a write must be refused whole, never truncated", n, stored)
	}
	for left > 0 {
		n := int(min(left, int64(max)))
		at := seq
		appendLines(t, c, full, at, line(n))
		left -= int64(n)
	}
	if err := c.Append(ctx(t), full, seq, [][]byte{makeLine(full, seq+1, 1)}); !errors.Is(err, sessionstore.ErrSessionTooLarge) {
		t.Fatalf("append to a session at MaxSessionBytes = %v, want ErrSessionTooLarge", err)
	}
	if n := len(readAll(t, c, full, 0)); uint64(n) != seq {
		t.Fatalf("full session holds %d lines, want %d", n, seq)
	}
}

func deleteSemantics(t *testing.T, h Harness) {
	c := fresh(t, h)
	id := sessionstore.SessionID("ses_del")
	neighbour := sessionstore.SessionID("ses_del2")

	if err := c.Delete(ctx(t), "ses_never_existed"); err != nil {
		t.Fatalf("delete of an unknown id = %v, want success", err)
	}
	if n := len(readAll(t, c, "ses_never_existed", 0)); n != 0 {
		t.Fatalf("unknown session reads %d lines, want an empty read", n)
	}
	if _, err := c.GetSummary(ctx(t), "ses_never_existed"); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("GetSummary of an unknown id = %v, want ErrNotFound", err)
	}

	for _, sid := range []sessionstore.SessionID{id, neighbour} {
		appendLines(t, c, sid, 0, makeLine(sid, 1, 100), makeLine(sid, 2, 100))
		if err := c.PutSummary(ctx(t), sid, []byte(`{"id":"`+string(sid)+`"}`)); err != nil {
			t.Fatalf("put summary: %v", err)
		}
	}
	if err := c.Delete(ctx(t), id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := len(readAll(t, c, id, 0)); n != 0 {
		t.Fatalf("deleted session reads %d lines", n)
	}
	if _, err := c.GetSummary(ctx(t), id); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("GetSummary after delete = %v, want ErrNotFound", err)
	}
	for _, it := range listAll(t, c, 3) {
		if it.ID == id {
			t.Fatalf("deleted session still listed")
		}
	}
	if n := len(readAll(t, c, neighbour, 0)); n != 2 {
		t.Fatalf("deleting %q changed %q: %d lines left, want 2", id, neighbour, n)
	}
	if _, err := c.GetSummary(ctx(t), neighbour); err != nil {
		t.Fatalf("deleting %q removed the summary of %q: %v", id, neighbour, err)
	}
	if err := c.Delete(ctx(t), id); err != nil {
		t.Fatalf("second delete = %v, want success", err)
	}
	appendLines(t, c, id, 0, makeLine(id, 1, 50))
	if n := len(readAll(t, c, id, 0)); n != 1 {
		t.Fatalf("recreated session holds %d lines, want 1", n)
	}
}

func listAll(t *testing.T, s sessionstore.Store, limit int) []sessionstore.SummaryItem {
	t.Helper()
	var items []sessionstore.SummaryItem
	token := ""
	for pages := 0; ; pages++ {
		if pages > 10000 {
			t.Fatalf("ListSummaries did not terminate")
		}
		page, err := s.ListSummaries(ctx(t), sessionstore.PageRequest{Token: token, Limit: limit})
		if err != nil {
			t.Fatalf("list summaries: %v", err)
		}
		items = append(items, page.Items...)
		if page.NextToken == "" {
			return items
		}
		token = page.NextToken
	}
}

func summaries(t *testing.T, h Harness) {
	c := fresh(t, h)

	if _, err := c.GetSummary(ctx(t), "ses_none"); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("GetSummary of an unknown id = %v, want ErrNotFound", err)
	}
	if items := listAll(t, c, 10); len(items) != 0 {
		t.Fatalf("empty store lists %d summaries", len(items))
	}

	want := map[sessionstore.SessionID][]byte{}
	for i := 0; i < 20; i++ {
		want[sessionstore.SessionID(fmt.Sprintf("ses_%02d", i))] = makeLine("sum", uint64(i), 200+i)
	}
	for i := 0; i < 3; i++ {
		want[sessionstore.SessionID(fmt.Sprintf("tri_%032x", i))] = []byte(fmt.Sprintf(`{"trigger":%d}`, i))
	}
	for i := 0; i < 2; i++ {
		want[sessionstore.SessionID(fmt.Sprintf("usr_%032x", i))] = []byte(fmt.Sprintf(`{"user":%d}`, i))
	}
	for id, sum := range want {
		if err := c.PutSummary(ctx(t), id, sum); err != nil {
			t.Fatalf("put summary %q: %v", id, err)
		}
	}
	for id, sum := range want {
		got, err := c.GetSummary(ctx(t), id)
		if err != nil || !bytes.Equal(got, sum) {
			t.Fatalf("GetSummary(%q) = %d bytes, %v; want the stored %d bytes", id, len(got), err, len(sum))
		}
	}

	replaced := []byte(`{"replaced":true}`)
	if err := c.PutSummary(ctx(t), "ses_00", replaced); err != nil {
		t.Fatalf("replace summary: %v", err)
	}
	want["ses_00"] = replaced

	check := func(limit int) []sessionstore.SummaryItem {
		items := listAll(t, c, limit)
		seen := map[sessionstore.SessionID]bool{}
		for _, it := range items {
			if seen[it.ID] {
				t.Fatalf("limit %d: %q listed twice", limit, it.ID)
			}
			seen[it.ID] = true
			if !bytes.Equal(it.Summary, want[it.ID]) {
				t.Fatalf("limit %d: listed summary of %q differs from the stored one", limit, it.ID)
			}
		}
		if len(items) != len(want) {
			t.Fatalf("limit %d: listed %d summaries, want %d", limit, len(items), len(want))
		}
		return items
	}
	paged := check(7)
	for _, limit := range []int{1, 25, 100, 0} {
		other := check(limit)
		for i := range paged {
			if paged[i].ID != other[i].ID {
				t.Fatalf("order differs between limit 7 and limit %d at position %d", limit, i)
			}
		}
	}
	first, err := c.ListSummaries(ctx(t), sessionstore.PageRequest{Limit: len(want)})
	if err != nil || first.NextToken != "" || len(first.Items) != len(want) {
		t.Fatalf("a page exactly as large as the listing = %d items, next %q, err %v; want all items and no next token", len(first.Items), first.NextToken, err)
	}
}

func conflictOnWrongExpectedSeq(t *testing.T, h Harness) {
	c := fresh(t, h)
	id := sessionstore.SessionID("ses_conflict")

	if err := c.Append(ctx(t), id, 1, [][]byte{makeLine(id, 1, 10)}); !errors.Is(err, sessionstore.ErrConflict) {
		t.Fatalf("new session with expectedSeq 1 = %v, want ErrConflict", err)
	}
	if n := len(readAll(t, c, id, 0)); n != 0 {
		t.Fatalf("rejected append created %d lines", n)
	}
	appendLines(t, c, id, 0, makeLine(id, 1, 10), makeLine(id, 2, 10), makeLine(id, 3, 10))
	for _, expected := range []uint64{0, 1, 2, 4, 100} {
		err := c.Append(ctx(t), id, expected, [][]byte{makeLine(id, 4, 10)})
		if !errors.Is(err, sessionstore.ErrConflict) {
			t.Fatalf("expectedSeq %d on a session of 3 lines = %v, want ErrConflict", expected, err)
		}
	}
	if n := len(readAll(t, c, id, 0)); n != 3 {
		t.Fatalf("rejected appends left %d lines, want 3", n)
	}
	appendLines(t, c, id, 3, makeLine(id, 4, 10))
}

func opaqueIDsAndLines(t *testing.T, h Harness) {
	c := fresh(t, h)
	ids := []sessionstore.SessionID{
		"../../etc/passwd", `a/b\c`, "CON", "nul.txt", "", "ses_ünïcode_日本", "tri_x", "usr_y", "ses_x.log", "ses_x.sum",
		sessionstore.SessionID(bytes.Repeat([]byte("long"), 1024)),
	}
	awkward := [][]byte{
		{},
		[]byte("one\ntwo\r\n"),
		{0, 0, 0},
		{0xff, 0xfe, 0xc3, 0x28},
		[]byte(`{"seq":99,"hash":"sha256:not-checked"}`),
	}
	for _, id := range ids {
		appendLines(t, c, id, 0, awkward...)
		appendLines(t, c, id, uint64(len(awkward)), makeLine(id, 6, 300))
		if err := c.PutSummary(ctx(t), id, []byte(fmt.Sprintf("summary of %d bytes of id", len(id)))); err != nil {
			t.Fatalf("put summary for %q: %v", id, err)
		}
	}
	for _, id := range ids {
		want := append(append([][]byte(nil), awkward...), makeLine(id, 6, 300))
		assertLines(t, readAll(t, c, id, 0), want)
		got, err := c.GetSummary(ctx(t), id)
		if err != nil || string(got) != fmt.Sprintf("summary of %d bytes of id", len(id)) {
			t.Fatalf("summary of %q = %q, %v", id, got, err)
		}
	}
	listed := map[sessionstore.SessionID]bool{}
	for _, it := range listAll(t, c, 4) {
		listed[it.ID] = true
	}
	for _, id := range ids {
		if !listed[id] {
			t.Fatalf("id %q is missing from ListSummaries", id)
		}
	}
}

func largeSession(t *testing.T, h Harness) {
	c := fresh(t, h)
	const (
		records = 10000
		total   = 64 << 20
		batch   = 100
	)
	id := sessionstore.SessionID("ses_large")
	size := func(seq uint64) int {
		n := total / records
		if int(seq-1) < total%records {
			n++
		}
		return n
	}

	start := time.Now()
	var written int64
	for seq := uint64(0); seq < records; seq += batch {
		lines := make([][]byte, batch)
		for i := range lines {
			s := seq + uint64(i) + 1
			lines[i] = makeLine(id, s, size(s))
			written += int64(len(lines[i]))
		}
		appendLines(t, c, id, seq, lines...)
	}
	if written != total {
		t.Fatalf("test bug: wrote %d bytes, want %d", written, total)
	}
	appended := time.Since(start)

	start = time.Now()
	var count, read uint64
	err := forEachLine(ctx(t), c, id, 0, func(seq uint64, line []byte) error {
		count++
		read += uint64(len(line))
		if !bytes.Equal(line, makeLine(id, seq, size(seq))) {
			return fmt.Errorf("line %d differs from the line appended (%d bytes, want %d)", seq, len(line), size(seq))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != records || read != total {
		t.Fatalf("read %d lines and %d bytes, want %d and %d", count, read, records, total)
	}
	t.Logf("large session: %d records, %d MiB: append %s, full read %s", records, total>>20, appended.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))

	mid := readAll(t, c, id, 5000)
	if len(mid) != records-5000 || !bytes.Equal(mid[0], makeLine(id, 5001, size(5001))) {
		t.Fatalf("read from seq 5000 returned %d lines, want %d starting at seq 5001", len(mid), records-5000)
	}
}
