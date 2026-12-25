package collie

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	topicListPath        = "/api/super/topics"
	topicOrganizePath    = topicListPath + "/organize"
	topicClosePath       = topicListPath + "/close"
	defaultTopicLimit    = 50
	topicOrganizeTimeout = 10 * time.Second
)

type topicSummary struct {
	Topic   string     `json:"topic"`
	Entries int        `json:"entries"`
	Workers int        `json:"workers"`
	Timers  int        `json:"timers"`
	Pinned  bool       `json:"pinned"`
	Closed  bool       `json:"closed,omitempty"`
	LastAt  *time.Time `json:"last_at"`
}

type topicListResult struct {
	Topics []topicSummary `json:"topics"`
}

type topicCloseRequest struct {
	Topic string `json:"topic"`
	Closed *bool  `json:"closed,omitempty"`
	// ReleaseDoneOneShots losslessly stops (hibernates) only quiescent oneshot
	// workers of the topic that already submitted a successful non-BLOCKED
	// report, then proceeds with the normal close. Workers that are really
	// running, blocked, errored, or non-oneshot reusable pools still block.
	ReleaseDoneOneShots bool `json:"release_done_oneshots,omitempty"`
}

type topicCloseResult struct {
	OK      bool   `json:"ok"`
	Topic   string `json:"topic"`
	Closed  bool   `json:"closed"`
	EntryID string `json:"entry_id,omitempty"`
	Changed bool   `json:"changed"`
	// ReleasedWorkers lists the oneshot workers losslessly released before close.
	ReleasedWorkers []string `json:"released_workers,omitempty"`
}

type liveTopicItem struct {
	Topic         string     `json:"topic,omitempty"`
	Title         string     `json:"title,omitempty"`
	RootID        string     `json:"root_id"`
	LatestID      string     `json:"latest_id"`
	FocusID       string     `json:"focus_id,omitempty"`
	LatestAt      *time.Time `json:"latest_at,omitempty"`
	LatestRole    string     `json:"latest_role,omitempty"`
	Pinned        bool       `json:"pinned,omitempty"`
	Unread        bool       `json:"unread,omitempty"`
	Stuck         bool       `json:"stuck,omitempty"`
	PendingKind   string     `json:"pending_kind,omitempty"`
	PendingIDs    []string   `json:"pending_ids,omitempty"`
	ActiveWorkers []string   `json:"active_workers,omitempty"`
	WaitingNext   *time.Time `json:"waiting_next,omitempty"`
	TaskID        string     `json:"task_id,omitempty"`
	TaskProgress  string     `json:"task_progress,omitempty"`
	Signals       []string   `json:"signals,omitempty"`
	Preview       string     `json:"preview,omitempty"`
}

type liveTaskItem struct {
	TaskID    string    `json:"task_id"`
	File      string    `json:"file"`
	Title     string    `json:"title,omitempty"`
	Topic     string    `json:"topic,omitempty"`
	Progress  string    `json:"progress,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

type topicLiveResult struct {
	Live          []liveTopicItem `json:"live"`
	UnlinkedTasks []liveTaskItem  `json:"unlinked_tasks,omitempty"`
}

type topicOrganizeRequest struct {
	From            string   `json:"from,omitempty"`
	ThreadRoot      string   `json:"thread_root,omitempty"`
	To              string   `json:"to"`
	Entries         []string `json:"entries,omitempty"`
	Workers         []string `json:"workers,omitempty"`
	Timers          []string `json:"timers,omitempty"`
	DryRun          bool     `json:"dry_run,omitempty"`
	RejectMerge     bool     `json:"reject_merge,omitempty"`
	RejectOverwrite bool     `json:"reject_overwrite,omitempty"`
}

type topicOrganizeResult struct {
	From           string `json:"from,omitempty"`
	To             string `json:"to"`
	Entries        int    `json:"entries"`
	Workers        int    `json:"workers"`
	Timers         int    `json:"timers"`
	Pinned         bool   `json:"pinned"`
	Closed         bool   `json:"closed,omitempty"`
	DryRun         bool   `json:"dry_run"`
	MergeTarget    string `json:"merge_target,omitempty"`
	TargetEntries  int    `json:"target_entries,omitempty"`
	TargetWorkers  int    `json:"target_workers,omitempty"`
	TargetTimers   int    `json:"target_timers,omitempty"`
	OverwriteCount int    `json:"overwrite_count,omitempty"`
	RootID         string `json:"root_id,omitempty"`
	Warning        string `json:"warning,omitempty"`
}

func (req *topicOrganizeRequest) validate() error {
	hasIDs := len(req.Entries)+len(req.Workers)+len(req.Timers) > 0
	modes := 0
	if req.From != "" {
		modes++
	}
	if req.ThreadRoot != "" {
		modes++
	}
	if hasIDs {
		modes++
	}
	if modes != 1 {
		return errors.New("specify exactly one of from, thread_root, or one or more entry, worker, or timer IDs")
	}
	if req.From != "" && strings.TrimSpace(req.From) == "" {
		return errors.New("from must be a non-empty topic")
	}
	if req.ThreadRoot != "" {
		req.ThreadRoot = strings.TrimSpace(req.ThreadRoot)
		if !isValidEntryID(req.ThreadRoot) {
			return errors.New("thread_root must be a valid entry ID")
		}
	}
	rawTo := strings.TrimSpace(req.To)
	to, err := normalizeTopicInput(rawTo)
	if err != nil {
		return err
	}
	if to == "" {
		return errors.New("to must be a non-empty topic")
	}
	if req.From != "" && req.From == rawTo {
		// Preserve the no-op for historical titles that normalize differently.
		req.To = req.From
		return nil
	}
	if cleanPinnedTopicName(to) != to || strings.HasPrefix(topicDocID(to), "topic:thread:") {
		return errors.New("to uses a reserved topic prefix")
	}
	req.To = to
	for _, ids := range [][]string{req.Entries, req.Workers, req.Timers} {
		for i, id := range ids {
			ids[i] = strings.TrimSpace(id)
			if ids[i] == "" {
				return errors.New("entry, worker, and timer IDs must be non-empty")
			}
		}
	}
	return nil
}

func (s *Server) superTopicList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := defaultTopicLimit
	if q.Has("limit") {
		var err error
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
	}
	if live := strings.TrimSpace(strings.ToLower(q.Get("live"))); live == "1" || live == "true" {
		res := s.sup.listLiveTopics(r.Context(), limit)
		writeJSON(w, http.StatusOK, res)
		return
	}
	topics, err := s.sup.listTopics(r.Context(), limit)
	if err != nil {
		log.Printf("list topics: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not list topics"})
		return
	}
	writeJSON(w, http.StatusOK, topicListResult{Topics: topics})
}

var (
	errTopicTargetNotFound    = errors.New("topic target not found")
	errTopicMergeConflict     = errors.New("target topic already exists")
	errTopicOverwriteConflict = errors.New("refusing to overwrite existing topic")
	errTopicHasActiveWork     = errors.New("topic has active work")
)

func (s *Server) superTopicClose(w http.ResponseWriter, r *http.Request) {
	var req topicCloseRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	wantClosed := true
	if req.Closed != nil {
		wantClosed = *req.Closed
	}
	var released []string
	if wantClosed && req.ReleaseDoneOneShots {
		rel, relErr := s.ReleaseDoneOneShotsForTopic(r.Context(), req.Topic)
		released = rel
		if relErr != nil {
			var closeErr *topicReleaseCloseError
			var persistErr *topicReleasePersistError
			switch {
			case errors.Is(relErr, errTopicRequired):
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": relErr.Error()})
			case errors.As(relErr, &persistErr):
				body := map[string]any{"error": persistErr.Error(), "code": "release_persist_failed"}
				if len(released) > 0 {
					body["released_workers"] = released
				}
				writeJSON(w, http.StatusInternalServerError, body)
			case errors.As(relErr, &closeErr):
				status := http.StatusBadGateway
				var he *HerdrError
				if errors.As(closeErr.err, &he) {
					status = http.StatusConflict
				}
				body := map[string]any{"error": closeErr.Error(), "code": "release_failed"}
				if len(released) > 0 {
					body["released_workers"] = released
				}
				writeJSON(w, status, body)
			default:
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": relErr.Error()})
			}
			return
		}
	}
	res, err := s.sup.SetTopicClosed(r.Context(), req.Topic, wantClosed)
	if err == nil && len(released) > 0 {
		res.ReleasedWorkers = released
	}
	switch {
	case errors.Is(err, errTopicRequired):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, errTopicHasActiveWork):
		body := map[string]any{"error": err.Error(), "code": "active_work"}
		if len(released) > 0 {
			body["released_workers"] = released
		}
		writeJSON(w, http.StatusConflict, body)
	case err != nil:
		log.Printf("close topic: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not update topic closed state"})
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

func (s *Server) superTopicOrganize(w http.ResponseWriter, r *http.Request) {
	var req topicOrganizeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := req.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	result, err := s.sup.organizeTopics(r.Context(), req)
	switch {
	case errors.Is(err, errTopicTargetNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, errTopicOverwriteConflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":           err.Error(),
			"code":            "overwrite_conflict",
			"from":            result.From,
			"to":              result.To,
			"entries":         result.Entries,
			"workers":         result.Workers,
			"timers":          result.Timers,
			"pinned":          result.Pinned,
			"dry_run":         true,
			"overwrite_count": result.OverwriteCount,
		})
	case errors.Is(err, errTopicMergeConflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":          err.Error(),
			"code":           "merge_conflict",
			"from":           result.From,
			"to":             result.To,
			"entries":        result.Entries,
			"workers":        result.Workers,
			"timers":         result.Timers,
			"pinned":         result.Pinned,
			"dry_run":        true,
			"merge_target":   result.MergeTarget,
			"target_entries": result.TargetEntries,
			"target_workers": result.TargetWorkers,
			"target_timers":  result.TargetTimers,
			"root_id":        result.RootID,
		})
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "topic organization timed out"})
	case err != nil:
		log.Printf("organize topics: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not organize topics"})
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

type topicItem struct {
	id, topic, thread, role, target string
	at                              time.Time
}

type topicInventory struct {
	entries, workers, timers []topicItem
	pins                     []string
	closed                   map[string]string
	liveEntries              []*Entry
	liveWorkers              map[string]*Worker
	waitingTimerTopics       map[string]WaitingTimerView
}

func (sp *Super) topicInventoryLocked(forSearch bool) topicInventory {
	inv := topicInventory{
		pins:               slices.Clone(sp.st.PinnedTopics),
		closed:             normalizeClosedTopics(sp.st.ClosedTopics),
		liveEntries:        make([]*Entry, 0, len(sp.st.Entries)),
		liveWorkers:        make(map[string]*Worker, len(sp.st.Workers)),
		waitingTimerTopics: activeWaitingTimersByTopic(sp.st),
	}
	for _, e := range sp.st.Entries {
		if e != nil {
			inv.entries = append(inv.entries, topicItem{id: e.ID, topic: e.Topic, thread: e.Thread, role: e.Role, at: e.At})
			if entryInThread(e, mainThread) {
				cp := Entry{
					ID: e.ID, Topic: e.Topic, Role: e.Role, Thread: e.Thread,
					At: e.At, Ref: e.Ref, InPlace: e.InPlace,
				}
				if e.Re != nil {
					q := *e.Re
					cp.Re = &q
				}
				inv.liveEntries = append(inv.liveEntries, &cp)
			}
		}
	}
	// The state loads all workers and timers, including ended ones.
	for _, w := range sp.st.Workers {
		if w != nil {
			at := w.CreatedAt
			if !forSearch {
				at = endedWorkerRefTime(w)
			}
			inv.workers = append(inv.workers, topicItem{id: w.Name, topic: w.Topic, thread: w.Thread, at: at})
			inv.liveWorkers[w.Name] = &Worker{
				Name: w.Name, Topic: w.Topic, Thread: w.Thread,
				OriginEntry: w.OriginEntry, CreatedAt: w.CreatedAt,
				Ended: w.Ended, Stopped: w.Stopped,
			}
		}
	}
	for _, timer := range sp.st.Timers {
		if timer == nil {
			continue
		}
		var at time.Time
		if timer.LastRun != nil {
			at = *timer.LastRun
		}
		inv.timers = append(inv.timers, topicItem{id: timer.ID, topic: timer.Topic, thread: timer.Thread, target: timer.Target, at: at})
	}
	return inv
}

type topicQuery func(string, ...any) (*sql.Rows, error)

func (sp *Super) topicQuery(ctx context.Context) topicQuery {
	return func(q string, args ...any) (*sql.Rows, error) {
		return sp.readDB().QueryContext(ctx, q, args...)
	}
}

// Read just the topic metadata for cold entries. The working set wins for
// overlapping rows and also includes objects that have yet to be flushed.
func (inv topicInventory) walkEntries(query topicQuery, visit func(topicItem)) error {
	live := make(map[string]topicItem, len(inv.entries))
	for _, item := range inv.entries {
		live[item.id] = item
	}
	rows, err := query(`SELECT id, COALESCE(json_extract(data,'$.topic'),''), thread, at,
		COALESCE(json_extract(data,'$.at'),''), COALESCE(json_extract(data,'$.role'),'') FROM entries WHERE json_valid(data)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item topicItem
		var seconds int64
		var rawAt string
		if err := rows.Scan(&item.id, &item.topic, &item.thread, &seconds, &rawAt, &item.role); err != nil {
			return err
		}
		if current, ok := live[item.id]; ok {
			visit(current)
			delete(live, item.id)
			continue
		}
		item.at, err = time.Parse(time.RFC3339Nano, rawAt)
		if err != nil && seconds != 0 {
			item.at = time.Unix(seconds, 0).UTC()
		}
		visit(item)
	}
	for _, item := range live {
		visit(item)
	}
	return rows.Err()
}

func (sp *Super) readTopicInventory(ctx context.Context, read func(topicInventory, topicQuery) error) error {
	ctx, cancel := context.WithTimeout(ctx, topicOrganizeTimeout)
	defer cancel()
	sp.flushMu.Lock()
	defer sp.flushMu.Unlock()
	sp.mu.Lock()
	inv := sp.topicInventoryLocked(false)
	sp.mu.Unlock()
	return read(inv, sp.topicQuery(ctx))
}

func (sp *Super) listTopics(ctx context.Context, limit int) ([]topicSummary, error) {
	byTopic := map[string]*topicSummary{}
	get := func(item topicItem) *topicSummary {
		row := byTopic[item.topic]
		if row == nil {
			row = &topicSummary{Topic: item.topic}
			byTopic[item.topic] = row
		}
		if !item.at.IsZero() && (row.LastAt == nil || item.at.After(*row.LastAt)) {
			at := item.at.UTC()
			row.LastAt = &at
		}
		return row
	}
	err := sp.readTopicInventory(ctx, func(inv topicInventory, query topicQuery) error {
		coldCount, coldMaxSec, liveSet, err := inv.aggregateColdEntries(query)
		if err != nil {
			return err
		}
		for tp, cnt := range coldCount {
			if cnt <= 0 {
				continue
			}
			row := get(topicItem{topic: tp})
			row.Entries += cnt
		}
		for _, item := range inv.entries {
			get(item).Entries++
		}
		for _, item := range inv.workers {
			get(item).Workers++
		}
		for _, item := range inv.timers {
			get(item).Timers++
		}
		pins := normalizePinnedTopics(inv.pins)
		seen := make([]bool, len(pins))
		for _, row := range byTopic {
			if i := slices.IndexFunc(pins, func(pin string) bool { return pinnedTopicEqual(pin, row.Topic) }); i >= 0 {
				row.Pinned = true
				seen[i] = true
			}
		}
		for i, pin := range pins {
			if !seen[i] {
				get(topicItem{topic: pin}).Pinned = true
			}
		}
		if len(inv.closed) > 0 {
			activeWorkersByTopic := map[string]bool{}
			for _, w := range inv.liveWorkers {
				if w != nil && !w.Ended && !w.Stopped && !w.Hibernating {
					if tk := normalizeTopicKey(w.Topic); tk != "" {
						activeWorkersByTopic[tk] = true
					}
				}
			}
			liveMaxN := map[string]int64{}
			for _, e := range inv.liveEntries {
				if e != nil && (e.Role == "user" || e.Role == "collie") {
					if tk := normalizeTopicKey(e.Topic); tk != "" {
						if n := idNum(e.ID); n > liveMaxN[tk] {
							liveMaxN[tk] = n
						}
					}
				}
			}
			for _, row := range byTopic {
				tk := cleanClosedTopicKey(row.Topic)
				if tk == "" {
					continue
				}
				archivedID, ok := inv.closed[tk]
				if !ok || activeWorkersByTopic[tk] || inv.waitingTimerTopics[tk].Topic != "" {
					continue
				}
				if archivedID != "" && liveMaxN[tk] > idNum(archivedID) {
					continue
				}
				row.Closed = true
			}
		}
		return resolveColdTopicLastAt(query, byTopic, coldCount, coldMaxSec, liveSet, limit)
	})
	if err != nil {
		return nil, err
	}
	out := make([]topicSummary, 0, len(byTopic))
	for _, item := range byTopic {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.LastAt != nil && b.LastAt != nil && !a.LastAt.Equal(*b.LastAt) {
			return a.LastAt.After(*b.LastAt)
		}
		if (a.LastAt == nil) != (b.LastAt == nil) {
			return a.LastAt != nil
		}
		return a.Topic < b.Topic
	})
	return out[:min(len(out), limit)], nil
}

// aggregateColdEntries summarizes cold SQLite entries (those not shadowed by
// inv.entries) using the entries_topic_at covering index on materialized
// entries.topic, avoiding table fetches and per-row JSON parsing on 30k+ rows.
// Any raw-SQL rows inserted with topic IS NULL are folded in via entries_topic_null.
func (inv topicInventory) aggregateColdEntries(query topicQuery) (map[string]int, map[string]int64, map[string]bool, error) {
	coldCount := map[string]int{}
	coldMaxSec := map[string]int64{}
	rows, err := query(`SELECT topic, COUNT(*), COALESCE(MAX(at),0)
		FROM entries WHERE topic IS NOT NULL GROUP BY topic`)
	if err != nil {
		return nil, nil, nil, err
	}
	for rows.Next() {
		var tp string
		var cnt int
		var maxAt int64
		if err := rows.Scan(&tp, &cnt, &maxAt); err != nil {
			rows.Close()
			return nil, nil, nil, err
		}
		coldCount[tp] = cnt
		coldMaxSec[tp] = maxAt
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, nil, err
	}
	rows.Close()

	liveSet := make(map[string]bool, len(inv.entries))
	liveIDs := make([]string, 0, len(inv.entries))
	for _, item := range inv.entries {
		if item.id != "" && !liveSet[item.id] {
			liveSet[item.id] = true
			liveIDs = append(liveIDs, item.id)
		}
	}

	// Fold in any unmaterialized rows (topic IS NULL, e.g. raw SQL inserts).
	// Empty in normal operation (0 index hits on entries_topic_null).
	nullRows, err := query(`SELECT id, COALESCE(json_extract(data,'$.topic'),''), at
		FROM entries WHERE topic IS NULL AND json_valid(data)`)
	if err != nil {
		return nil, nil, nil, err
	}
	var nullMaxSec map[string]int64
	for nullRows.Next() {
		var id, tp string
		var at int64
		if err := nullRows.Scan(&id, &tp, &at); err != nil {
			nullRows.Close()
			return nil, nil, nil, err
		}
		if liveSet[id] {
			continue
		}
		if nullMaxSec == nil {
			nullMaxSec = map[string]int64{}
		}
		if prev, ok := nullMaxSec[tp]; !ok || at > prev {
			nullMaxSec[tp] = at
		}
		coldCount[tp]++
		if coldCount[tp] == 1 || at > coldMaxSec[tp] {
			coldMaxSec[tp] = at
		}
	}
	if err := nullRows.Err(); err != nil {
		nullRows.Close()
		return nil, nil, nil, err
	}
	nullRows.Close()

	if len(liveIDs) == 0 {
		return coldCount, coldMaxSec, liveSet, nil
	}

	recomputeMax := map[string]bool{}
	const batchSize = 400
	for start := 0; start < len(liveIDs); start += batchSize {
		end := min(start+batchSize, len(liveIDs))
		batch := liveIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		q := `SELECT id, topic, at FROM entries WHERE topic IS NOT NULL AND id IN (` +
			strings.Repeat("?,", len(batch)-1) + `?)`
		brows, err := query(q, args...)
		if err != nil {
			return nil, nil, nil, err
		}
		for brows.Next() {
			var id, dbTopic string
			var dbAt int64
			if err := brows.Scan(&id, &dbTopic, &dbAt); err != nil {
				brows.Close()
				return nil, nil, nil, err
			}
			coldCount[dbTopic]--
			if dbAt >= coldMaxSec[dbTopic] {
				recomputeMax[dbTopic] = true
			}
		}
		if err := brows.Err(); err != nil {
			brows.Close()
			return nil, nil, nil, err
		}
		brows.Close()
	}

	for tp := range recomputeMax {
		if coldCount[tp] <= 0 {
			delete(coldCount, tp)
			delete(coldMaxSec, tp)
			continue
		}
		mrows, err := query(`SELECT id, at FROM entries
			WHERE topic IS NOT NULL AND topic = ?
			ORDER BY at DESC`, tp)
		if err != nil {
			return nil, nil, nil, err
		}
		found := false
		for mrows.Next() {
			var id string
			var at int64
			if err := mrows.Scan(&id, &at); err != nil {
				mrows.Close()
				return nil, nil, nil, err
			}
			if liveSet[id] {
				continue
			}
			coldMaxSec[tp] = at
			found = true
			break
		}
		if err := mrows.Err(); err != nil {
			mrows.Close()
			return nil, nil, nil, err
		}
		mrows.Close()
		if ns, ok := nullMaxSec[tp]; ok && (!found || ns > coldMaxSec[tp]) {
			coldMaxSec[tp] = ns
			found = true
		}
		if !found {
			delete(coldCount, tp)
			delete(coldMaxSec, tp)
		}
	}
	return coldCount, coldMaxSec, liveSet, nil
}

// resolveColdTopicLastAt fetches exact RFC3339Nano timestamps only for cold-winning
// topics that can rank inside the top `limit` (using the entries_topic_at index).
func resolveColdTopicLastAt(query topicQuery, byTopic map[string]*topicSummary, coldCount map[string]int, coldMaxSec map[string]int64, liveSet map[string]bool, limit int) error {
	type cand struct {
		row      *topicSummary
		hasTime  bool
		upperSec int64
		needCold bool
		coldSec  int64
	}
	cands := make([]cand, 0, len(byTopic))
	for tp, row := range byTopic {
		c := cand{row: row}
		if row.LastAt != nil {
			c.hasTime = true
			c.upperSec = row.LastAt.Unix()
		}
		if coldCount[tp] > 0 {
			sec := coldMaxSec[tp]
			c.coldSec = sec
			if !c.hasTime || sec >= c.upperSec {
				c.needCold = true
				if !c.hasTime || sec > c.upperSec {
					if sec > 0 {
						c.upperSec = sec
						c.hasTime = true
					}
				}
			}
		}
		cands = append(cands, c)
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.hasTime != b.hasTime {
			return a.hasTime
		}
		if a.upperSec != b.upperSec {
			return a.upperSec > b.upperSec
		}
		return a.row.Topic < b.row.Topic
	})
	hasCutoff := limit > 0 && len(cands) > limit
	var cutoffHasTime bool
	var cutoffSec int64
	if hasCutoff {
		cutoffHasTime = cands[limit-1].hasTime
		cutoffSec = cands[limit-1].upperSec
	}
	for i := range cands {
		c := &cands[i]
		if !c.needCold {
			continue
		}
		// Any topic strictly below the top-limit second (accounting for up to
		// 999ms sub-second offset and zero-at legacy rows) cannot enter the
		// top `limit` output, so skip its index lookup.
		if hasCutoff && cutoffHasTime && c.coldSec > 0 && c.upperSec < cutoffSec {
			// Populate a coarse LastAt only if needed for sorting below cutoff.
			at := time.Unix(c.coldSec, 0).UTC()
			if c.row.LastAt == nil || at.After(*c.row.LastAt) {
				c.row.LastAt = &at
			}
			continue
		}
		rows, err := query(`SELECT id, COALESCE(json_extract(data,'$.at'),'')
			FROM entries
			WHERE topic IS NOT NULL AND topic = ? AND at = ?
			UNION ALL
			SELECT id, COALESCE(json_extract(data,'$.at'),'')
			FROM entries
			WHERE topic IS NULL AND json_valid(data) AND COALESCE(json_extract(data,'$.topic'),'') = ? AND at = ?`,
			c.row.Topic, c.coldSec, c.row.Topic, c.coldSec)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, rawAt string
			if err := rows.Scan(&id, &rawAt); err != nil {
				rows.Close()
				return err
			}
			if liveSet[id] {
				continue
			}
			at, perr := time.Parse(time.RFC3339Nano, rawAt)
			if perr != nil && c.coldSec != 0 {
				at = time.Unix(c.coldSec, 0).UTC()
			}
			if !at.IsZero() && (c.row.LastAt == nil || at.After(*c.row.LastAt)) {
				u := at.UTC()
				c.row.LastAt = &u
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	return nil
}

type topicOverwriteSample struct {
	kind  string
	id    string
	topic string
}

type topicChanges struct {
	entries, workers, timers map[string]bool
	pins                     []string
	closed                   map[string]string
	closedChanged            bool
	affected                 map[string]bool
	aggs                     map[string]*topicAgg
	mergeTarget              string
	targetEntries            int
	targetWorkers            int
	targetTimers             int
	overwriteCount           int
	overwriteSamples         []topicOverwriteSample
	rootID                   string
	rootAt                   time.Time
}

func (p *topicChanges) recordOverwrite(kind, id, topic string) {
	p.overwriteCount++
	if len(p.overwriteSamples) < 3 {
		p.overwriteSamples = append(p.overwriteSamples, topicOverwriteSample{
			kind:  kind,
			id:    id,
			topic: cleanTopic(topic),
		})
	}
}

func (p topicChanges) hasOverwrite() bool {
	return p.overwriteCount > 0
}

func (p topicChanges) overwriteError() error {
	if p.overwriteCount == 0 {
		return nil
	}
	parts := make([]string, 0, len(p.overwriteSamples))
	for _, s := range p.overwriteSamples {
		parts = append(parts, fmt.Sprintf("%s %s (%q)", s.kind, s.id, s.topic))
	}
	detail := strings.Join(parts, ", ")
	if p.overwriteCount > len(p.overwriteSamples) {
		detail += fmt.Sprintf(", and %d more", p.overwriteCount-len(p.overwriteSamples))
	}
	return fmt.Errorf("%w on %d item(s): %s; pass --force to overwrite", errTopicOverwriteConflict, p.overwriteCount, detail)
}

func (p topicChanges) any() bool {
	return len(p.entries)+len(p.workers)+len(p.timers) > 0 || p.pins != nil || p.closedChanged
}

func (p topicChanges) hasMergeTarget() bool {
	return p.mergeTarget != ""
}

func (p topicChanges) result(req topicOrganizeRequest) topicOrganizeResult {
	res := topicOrganizeResult{
		From:          req.From,
		To:            req.To,
		DryRun:        req.DryRun,
		Entries:       len(p.entries),
		Workers:       len(p.workers),
		Timers:        len(p.timers),
		Pinned:        p.pins != nil,
		Closed:        p.closedChanged,
		MergeTarget:   p.mergeTarget,
		TargetEntries: p.targetEntries,
		TargetWorkers: p.targetWorkers,
		TargetTimers:  p.targetTimers,
		RootID:        p.rootID,
	}
	if req.RejectOverwrite {
		res.OverwriteCount = p.overwriteCount
	}
	return res
}

func topicIDSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func isEarlierTopicRoot(candID string, candAt time.Time, curID string, curAt time.Time) bool {
	if curID == "" {
		return true
	}
	cn, kn := idNum(candID), idNum(curID)
	if cn > 0 && kn > 0 && cn != kn {
		return cn < kn
	}
	if !candAt.IsZero() && !curAt.IsZero() && !candAt.Equal(curAt) {
		return candAt.Before(curAt)
	}
	return candID < curID
}

func (inv topicInventory) resolveThreadRoot(req topicOrganizeRequest, query topicQuery) (topicOrganizeRequest, error) {
	if req.ThreadRoot == "" {
		return req, nil
	}
	liveByID := make(map[string]*Entry, len(inv.liveEntries))
	childrenByParent := map[string][]string{}
	for _, e := range inv.liveEntries {
		liveByID[e.ID] = e
		if e.Re != nil && e.Re.Entry != "" {
			childrenByParent[e.Re.Entry] = append(childrenByParent[e.Re.Entry], e.ID)
		}
	}
	// Seed SQLite recursive walk with the anchor plus any connected live
	// ancestors/descendants (covering unflushed replies atop a cold root).
	seedSeen := map[string]bool{req.ThreadRoot: true}
	seeds := []string{req.ThreadRoot}
	for head := 0; head < len(seeds); head++ {
		cur := seeds[head]
		if e := liveByID[cur]; e != nil && e.Re != nil && e.Re.Entry != "" && !seedSeen[e.Re.Entry] {
			seedSeen[e.Re.Entry] = true
			seeds = append(seeds, e.Re.Entry)
		}
		for _, child := range childrenByParent[cur] {
			if !seedSeen[child] {
				seedSeen[child] = true
				seeds = append(seeds, child)
			}
		}
	}
	members := make([]*Entry, 0, len(inv.liveEntries)+len(seeds))
	if query != nil {
		rawRoots, _ := json.Marshal(seeds)
		rows, err := query(topicMembersQuery, "[]", string(rawRoots))
		if err != nil {
			return req, err
		}
		defer rows.Close()
		for rows.Next() {
			var e Entry
			var q Quote
			var at string
			if err := rows.Scan(&e.ID, &e.Topic, &e.Role, &at, &e.Ref, &q.Entry, &q.Worker, &q.Who, &q.WorkerID, &e.InPlace); err != nil {
				return req, err
			}
			if liveByID[e.ID] != nil {
				continue
			}
			e.At, _ = time.Parse(time.RFC3339Nano, at)
			if q.Entry != "" || q.Worker != "" || q.Who != "" {
				e.Re = &q
			}
			members = append(members, &e)
		}
		if err := rows.Err(); err != nil {
			return req, err
		}
	}
	members = append(members, inv.liveEntries...)
	sort.Slice(members, func(i, j int) bool { return idNum(members[i].ID) < idNum(members[j].ID) })
	groups := buildTopicGroups(members, inv.liveWorkers)
	idx := slices.IndexFunc(groups, func(g SuperTopicView) bool {
		return g.RootID == req.ThreadRoot || slices.Contains(g.EntryIDs, req.ThreadRoot)
	})
	if idx < 0 || len(groups[idx].EntryIDs) == 0 {
		return req, fmt.Errorf("%w: entry %q", errTopicTargetNotFound, req.ThreadRoot)
	}
	g := groups[idx]
	resolved := req
	resolved.ThreadRoot = ""
	if g.Topic != "" {
		resolved.From = g.Topic
		return resolved, nil
	}
	resolved.Entries = slices.Clone(g.EntryIDs)
	owned := map[string]bool{}
	for name, link := range g.WorkerLinks {
		if link.Owns && name != "" {
			owned[name] = true
			resolved.Workers = append(resolved.Workers, name)
		}
	}
	slices.Sort(resolved.Workers)
	for _, tm := range inv.timers {
		if tm.topic == "" && tm.target != "" && owned[tm.target] {
			resolved.Timers = append(resolved.Timers, tm.id)
		}
	}
	return resolved, nil
}

func (inv topicInventory) plan(req topicOrganizeRequest, query topicQuery) (topicChanges, error) {
	origThreadRoot := req.ThreadRoot
	resolved, err := inv.resolveThreadRoot(req, query)
	if err != nil {
		return topicChanges{}, err
	}
	req = resolved
	if req.From != "" && req.From == req.To {
		return topicChanges{}, nil
	}
	toKey := normalizeTopicKey(req.To)
	p := topicChanges{
		entries: map[string]bool{}, workers: map[string]bool{}, timers: map[string]bool{},
		affected: map[string]bool{toKey: true}, aggs: map[string]*topicAgg{},
	}
	entries, workers, timers := topicIDSet(req.Entries), topicIDSet(req.Workers), topicIDSet(req.Timers)
	recordMergeTarget := func(label string) {
		label = cleanTopic(label)
		if label == "" {
			return
		}
		if p.mergeTarget == "" || (p.mergeTarget != req.To && label == req.To) {
			p.mergeTarget = label
		}
	}
	var untaggedMatchedEntries, untaggedMatchedWorkers []string
	move := func(kind string, it topicItem, missing, changes map[string]bool) (string, bool) {
		match := missing[it.id] || (req.From != "" && it.topic == req.From)
		delete(missing, it.id)
		if match && it.topic != req.To {
			changes[it.id] = true
			if req.RejectOverwrite {
				if cleanTopic(it.topic) != "" {
					p.recordOverwrite(kind, it.id, it.topic)
				} else if req.From == "" {
					switch kind {
					case "entry":
						untaggedMatchedEntries = append(untaggedMatchedEntries, it.id)
					case "worker":
						untaggedMatchedWorkers = append(untaggedMatchedWorkers, it.id)
					}
				}
			}
			p.affected[normalizeTopicKey(it.topic)] = true
			return req.To, true
		}
		return it.topic, match
	}
	if err := inv.walkEntries(query, func(it topicItem) {
		topic, matched := move("entry", it, entries, p.entries)
		if !matched && toKey != "" && normalizeTopicKey(it.topic) == toKey {
			p.targetEntries++
			recordMergeTarget(it.topic)
		}
		if toKey != "" && normalizeTopicKey(topic) == toKey &&
			(it.thread == "" || it.thread == mainThread) &&
			(it.role == "user" || it.role == "collie") &&
			isEarlierTopicRoot(it.id, it.at, p.rootID, p.rootAt) {
			p.rootID = it.id
			p.rootAt = it.at
		}
		if !req.DryRun {
			addTopicAgg(p.aggs, topic, it.at, it.thread, it.id)
		}
	}); err != nil {
		return p, err
	}
	for _, it := range inv.workers {
		topic, matched := move("worker", it, workers, p.workers)
		if !matched && toKey != "" && normalizeTopicKey(it.topic) == toKey {
			p.targetWorkers++
			recordMergeTarget(it.topic)
		}
		if !req.DryRun {
			addTopicAgg(p.aggs, topic, it.at, it.thread, it.id)
		}
	}
	for _, it := range inv.timers {
		_, matched := move("timer", it, timers, p.timers)
		if !matched && toKey != "" && normalizeTopicKey(it.topic) == toKey {
			p.targetTimers++
			recordMergeTarget(it.topic)
		}
	}
	var absent []string
	for _, group := range []struct {
		kind string
		ids  map[string]bool
	}{{"entry", entries}, {"worker", workers}, {"timer", timers}} {
		var ids []string
		for id := range group.ids {
			ids = append(ids, strconv.Quote(id))
		}
		if len(ids) > 0 {
			slices.Sort(ids)
			absent = append(absent, group.kind+" "+strings.Join(ids, ", "))
		}
	}
	if len(absent) > 0 {
		return p, fmt.Errorf("%w: %s", errTopicTargetNotFound, strings.Join(absent, ", "))
	}
	if req.RejectOverwrite && req.From == "" && (len(untaggedMatchedEntries) > 0 || len(untaggedMatchedWorkers) > 0) {
		liveByID := make(map[string]*Entry, len(inv.liveEntries))
		for _, e := range inv.liveEntries {
			liveByID[e.ID] = e
		}
		coldCache := map[string]*Entry{}
		var lookupEntry func(string) *Entry
		lookupEntry = func(id string) *Entry {
			id = strings.TrimSpace(id)
			if id == "" {
				return nil
			}
			if e, ok := liveByID[id]; ok {
				return e
			}
			if e, ok := coldCache[id]; ok {
				return e
			}
			if query == nil {
				coldCache[id] = nil
				return nil
			}
			rows, qerr := query(`SELECT data FROM entries WHERE id = ?`, id)
			if qerr != nil {
				coldCache[id] = nil
				return nil
			}
			var found *Entry
			if rows.Next() {
				var raw string
				var e Entry
				if rows.Scan(&raw) == nil && json.Unmarshal([]byte(raw), &e) == nil {
					found = &e
				}
			}
			rows.Close()
			coldCache[id] = found
			return found
		}
		for _, id := range untaggedMatchedEntries {
			if e := lookupEntry(id); e != nil {
				if inh := effectiveEntryTopicDisplay(e, inv.liveWorkers, lookupEntry); inh != "" && topicsConflict(inh, req.To) {
					p.recordOverwrite("entry", id, inh)
				}
			}
		}
		for _, name := range untaggedMatchedWorkers {
			if w := inv.liveWorkers[name]; w != nil && strings.TrimSpace(w.OriginEntry) != "" {
				if orig := lookupEntry(w.OriginEntry); orig != nil {
					if inh := effectiveEntryTopicDisplay(orig, inv.liveWorkers, lookupEntry); inh != "" && topicsConflict(inh, req.To) {
						p.recordOverwrite("worker", name, inh)
					}
				}
			}
		}
	}
	for _, pin := range inv.pins {
		if req.From != "" && pinnedTopicEqual(pin, req.From) {
			continue
		}
		if pinnedTopicEqual(pin, req.To) {
			recordMergeTarget(pin)
		}
	}
	if req.From != "" {
		next := slices.Clone(inv.pins)
		for i, pin := range next {
			if pinnedTopicEqual(pin, req.From) {
				next[i] = req.To
			}
		}
		if !slices.Equal(next, inv.pins) {
			p.pins = normalizePinnedTopics(next)
			p.affected[normalizeTopicKey(req.From)] = true
		}
	}
	if len(inv.closed) > 0 {
		var srcClosedKeys []string
		if fk := cleanClosedTopicKey(req.From); fk != "" && fk != toKey {
			if _, ok := inv.closed[fk]; ok {
				srcClosedKeys = append(srcClosedKeys, fk)
			}
		}
		if rk := cleanClosedTopicKey(origThreadRoot); rk != "" && rk != toKey && !slices.Contains(srcClosedKeys, rk) {
			if _, ok := inv.closed[rk]; ok {
				srcClosedKeys = append(srcClosedKeys, rk)
			}
		}
		if len(srcClosedKeys) > 0 {
			nextClosed := maps.Clone(inv.closed)
			var migratedEntryID string
			for _, sk := range srcClosedKeys {
				migratedEntryID = maxEntryID(migratedEntryID, nextClosed[sk])
				delete(nextClosed, sk)
				p.affected[sk] = true
			}
			if toKey != "" {
				if existingToID, toWasClosed := inv.closed[toKey]; toWasClosed {
					nextClosed[toKey] = maxEntryID(existingToID, migratedEntryID)
				} else if !p.hasMergeTarget() {
					// Pure rename of a closed topic preserves its closed state;
					// merging a closed topic into an open topic keeps target open.
					nextClosed[toKey] = migratedEntryID
				}
			}
			nextClosed = normalizeClosedTopics(nextClosed)
			if !maps.Equal(nextClosed, inv.closed) {
				p.closed = nextClosed
				p.closedChanged = true
			}
		}
	}
	if req.RejectOverwrite && req.From != "" && p.overwriteCount == 0 && (p.pins != nil || p.closedChanged) {
		p.recordOverwrite("topic", req.From, req.From)
	}
	if !req.DryRun {
		maps.DeleteFunc(p.aggs, func(key string, _ *topicAgg) bool { return !p.affected[key] })
	}
	return p, nil
}

func (sp *Super) organizeTopics(ctx context.Context, req topicOrganizeRequest) (topicOrganizeResult, error) {
	result := topicOrganizeResult{From: req.From, To: req.To, DryRun: req.DryRun}
	if req.From == req.To {
		return result, nil
	}
	ctx, cancel := context.WithTimeout(ctx, topicOrganizeTimeout)
	defer cancel()
	if req.DryRun {
		err := sp.readTopicInventory(ctx, func(inv topicInventory, query topicQuery) error {
			plan, err := inv.plan(req, query)
			result = plan.result(req)
			if err == nil && req.RejectOverwrite && plan.hasOverwrite() {
				result.Warning = fmt.Sprintf("would overwrite existing topic on %d item(s); pass --force to apply", plan.overwriteCount)
			}
			return err
		})
		return result, err
	}
	// The startup backfill bypasses searchSyncMu. Wait before taking writer
	// locks so its old topic documents cannot be published after this commit.
	if sp.searchBackfillDone != nil {
		select {
		case <-sp.searchBackfillDone:
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
	result, err := sp.commitTopicChanges(ctx, req)
	if err == nil && result.Entries+result.Workers > 0 {
		if err := sp.writeMessages(); err != nil {
			log.Printf("refresh messages.md after topic organization: %v", err)
			result.Warning = "topics committed; could not refresh messages.md"
		}
	}
	return result, err
}

func (sp *Super) commitTopicChanges(ctx context.Context, req topicOrganizeRequest) (topicOrganizeResult, error) {
	// Maintenance removes disabled timers before reconciling live state. Keep
	// that gap outside this write, then follow the chat history writer order.
	sp.dbMaintMu.Lock()
	defer sp.dbMaintMu.Unlock()
	sp.flushMu.Lock()
	defer sp.flushMu.Unlock()

	// Scan historical metadata without holding mu. flushMu keeps the window
	// from trimming while the scan is in progress. A live mutation that can
	// change membership increments dirtyGen and forces an in-transaction replan.
	sp.mu.Lock()
	inv, gen := sp.topicInventoryLocked(true), sp.dirtyGen
	sp.mu.Unlock()
	plan, planErr := inv.plan(req, sp.topicQuery(ctx))
	if planErr != nil && !errors.Is(planErr, errTopicTargetNotFound) {
		return plan.result(req), planErr
	}

	sp.searchSyncMu.Lock()
	defer sp.searchSyncMu.Unlock()
	sp.mu.Lock()
	defer sp.mu.Unlock()

	stale := sp.dirtyGen != gen
	if !stale && (planErr != nil || !plan.any()) {
		return plan.result(req), planErr
	}
	if !stale && req.RejectOverwrite && plan.hasOverwrite() {
		res := plan.result(req)
		res.DryRun = true
		return res, plan.overwriteError()
	}
	if !stale && req.RejectMerge && plan.hasMergeTarget() {
		res := plan.result(req)
		res.DryRun = true
		return res, errTopicMergeConflict
	}
	searchDelta := map[string]string{}
	revision := sp.st.ChatRevision + 1
	applied, err := withSQLiteWrite(ctx, sp.db, topicOrganizeTimeout, func(tx sqlExecer) (bool, error) {
		if stale {
			plan, planErr = sp.topicInventoryLocked(true).plan(req, tx.Query)
			if planErr != nil || !plan.any() {
				return false, planErr
			}
			if req.RejectOverwrite && plan.hasOverwrite() {
				return false, plan.overwriteError()
			}
			if req.RejectMerge && plan.hasMergeTarget() {
				return false, errTopicMergeConflict
			}
		}
		return true, sp.writeTopicChangesLocked(tx, req.To, plan, revision, searchDelta)
	})
	if applied {
		sp.publishTopicChangesLocked(req.To, plan, revision, searchDelta)
	}
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	res := plan.result(req)
	if errors.Is(err, errTopicMergeConflict) || errors.Is(err, errTopicOverwriteConflict) {
		res.DryRun = true
	}
	return res, err
}

// Patch existing JSON in place so unknown fields and the separate columns for
// provenance, reactions, and timestamps survive reclassification.
func updateTopicRow(tx sqlExecer, table, key, id, to string) (bool, error) {
	var (
		result sql.Result
		err    error
	)
	if table == "entries" {
		result, err = tx.Exec("UPDATE entries SET data=json_set(data,'$.topic',?), topic=? WHERE "+key+"=?", to, to, id)
	} else {
		result, err = tx.Exec("UPDATE "+table+" SET data=json_set(data,'$.topic',?) WHERE "+key+"=?", to, id)
	}
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (sp *Super) writeTopicChangesLocked(tx sqlExecer, to string, p topicChanges, revision int, searchDelta map[string]string) error {
	index := func(doc searchDoc) error {
		searchDelta[doc.DocID] = doc.Hash
		return upsertSearchDoc(tx, doc)
	}
	pinned := sp.pinnedSetLocked()
	live := make(map[string]*Entry, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if e != nil && p.entries[e.ID] {
			live[e.ID] = e
		}
	}
	newIDs := false
	for id := range p.entries {
		stored, err := updateTopicRow(tx, "entries", "id", id, to)
		if err != nil {
			return err
		}
		e := live[id]
		if e == nil {
			var raw, label, url string
			var handoff int
			if err := tx.QueryRow(`SELECT data, source_label, source_url, source_handoff
				FROM entries WHERE id=?`, id).Scan(&raw, &label, &url, &handoff); err != nil {
				return err
			}
			var ok bool
			e, ok = hydrateEntryRow(raw, label, url, handoff)
			if !ok || e.ID != id {
				return fmt.Errorf("invalid stored entry %q", id)
			}
		}
		next := *e
		next.Topic = to
		if !stored {
			newIDs = true
			if err := writeEntryWithSearch(tx, insertEntrySQL, &next, pinned); err != nil {
				return err
			}
			if searchEntryIndexable(&next) {
				doc := searchDocForEntry(&next, pinned)
				searchDelta[doc.DocID] = doc.Hash
			}
			for _, doc := range searchDocsForEntryFiles(&next) {
				if err := index(doc); err != nil {
					return err
				}
			}
		} else if searchEntryIndexable(&next) {
			if err := index(searchDocForEntry(&next, pinned)); err != nil {
				return err
			}
		}
	}
	for name := range p.workers {
		next := *sp.st.Workers[name]
		next.Topic = to
		stored, err := updateTopicRow(tx, "workers", "name", name, to)
		if err != nil {
			return err
		}
		if !stored {
			raw, err := json.Marshal(&next)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO workers(name,created_at,label,origin_entry,data) VALUES(?,?,?,?,?)`,
				name, next.CreatedAt.Unix(), next.Label, next.OriginEntry, string(raw)); err != nil {
				return err
			}
		}
		if err := index(searchDocForWorker(&next)); err != nil {
			return err
		}
	}
	for _, timer := range sp.st.Timers {
		if timer == nil || !p.timers[timer.ID] {
			continue
		}
		stored, err := updateTopicRow(tx, "timers", "id", timer.ID, to)
		if err != nil {
			return err
		}
		if !stored {
			newIDs = true
			next := *timer
			next.Topic = to
			raw, err := json.Marshal(&next)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO timers(id,data) VALUES(?,?)`, next.ID, string(raw)); err != nil {
				return err
			}
		}
	}
	if newIDs {
		if _, err := tx.Exec(upsertKVSQL, "seq", strconv.Itoa(sp.st.Seq)); err != nil {
			return err
		}
	}
	if p.pins != nil {
		raw, err := json.Marshal(p.pins)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(upsertKVSQL, "pinned_topics", string(raw)); err != nil {
			return err
		}
	}
	if p.closedChanged {
		closedMap := p.closed
		if closedMap == nil {
			closedMap = map[string]string{}
		}
		raw, err := json.Marshal(closedMap)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(upsertKVSQL, "closed_topics", string(raw)); err != nil {
			return err
		}
	}
	// The existing revision invalidates earlier pages and in-flight pagers.
	if _, err := tx.Exec(upsertKVSQL, "chat_revision", strconv.Itoa(revision)); err != nil {
		return err
	}
	if agg := p.aggs[normalizeTopicKey(to)]; agg != nil {
		agg.label = to
	}
	for _, doc := range topicDocsFromAggs(p.aggs) {
		if err := index(doc); err != nil {
			return err
		}
	}
	for key := range p.affected {
		if key == "" || p.aggs[key] != nil {
			continue
		}
		id := "topic:" + key
		if strings.HasPrefix(key, "thread:") {
			// Older labels can share a document ID with a thread. Keep
			// thread documents, whose routes have no explicit topic.
			var explicit bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM search_docs WHERE doc_id=?
				AND json_extract(route_json,'$.topic') IS NOT NULL)`, id).Scan(&explicit); err != nil {
				return err
			}
			if !explicit {
				continue
			}
		}
		if err := deleteSearchDoc(tx, id); err != nil {
			return err
		}
		searchDelta[id] = ""
	}
	return nil
}

func (sp *Super) publishTopicChangesLocked(to string, p topicChanges, revision int, searchDelta map[string]string) {
	for i, e := range sp.st.Entries {
		if e != nil && p.entries[e.ID] {
			next := *e
			next.Topic = to
			sp.st.Entries[i] = &next
		}
	}
	for id := range p.entries {
		delete(sp.entryCache, id)
	}
	for name := range p.workers {
		// Worker identity is shared with in-flight spawn and stop operations.
		sp.st.Workers[name].Topic = to
	}
	for _, timer := range sp.st.Timers {
		if timer != nil && p.timers[timer.ID] {
			timer.Topic = to
		}
	}
	if p.pins != nil {
		sp.st.PinnedTopics = p.pins
	}
	if p.closedChanged {
		sp.st.ClosedTopics = maps.Clone(p.closed)
	}
	if sp.saved != nil {
		for id := range p.entries {
			delete(sp.saved.entries, id)
		}
		for name := range p.workers {
			sp.saved.invalidateWorker(name)
		}
		for id := range p.timers {
			sp.saved.invalidateTimer(id)
		}
		sp.saved.topicAggs = nil
		delete(sp.saved.kv, "pinned_topics")
		delete(sp.saved.kv, "closed_topics")
		delete(sp.saved.kv, "chat_revision")
		delete(sp.saved.kv, "seq")
		sp.saved.ensureMaps()
		for id, hash := range searchDelta {
			if hash == "" {
				delete(sp.saved.search, id)
			} else {
				sp.saved.search[id] = hash
			}
		}
	}
	sp.st.ChatRevision = revision
	sp.lastChatDelete = nil
	sp.broadcastSSELocked()
}

func (sp *Super) activeTopicBlockerLocked(key string) string {
	if sp == nil || sp.st == nil || key == "" {
		return ""
	}
	names := make([]string, 0, len(sp.st.Workers))
	for name := range sp.st.Workers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w := sp.st.Workers[name]
		// Only ended or explicitly stopped workers are finished; a worker with
		// Hibernating=true && Ended=false still has an in-flight, rollbackable
		// workspace close and must continue blocking concurrent topic closes.
		if w == nil || w.Ended || w.Stopped {
			continue
		}
		if sp.topicWorkerBelongsToKeyLocked(w, key) {
			return "active worker " + w.Name
		}
	}
	if wt, ok := activeWaitingTimersByTopic(sp.st)[key]; ok && wt.Topic != "" {
		return "active waiting timer"
	}
	return ""
}

// topicWorkerBelongsToKeyLocked reports whether w is associated with the
// normalized closed-topic key, resolving the originating entry when the worker
// only carries an origin entry id.
func (sp *Super) topicWorkerBelongsToKeyLocked(w *Worker, key string) bool {
	if w == nil || key == "" {
		return false
	}
	wtk := cleanClosedTopicKey(w.Topic)
	if wtk == "" && w.OriginEntry != "" {
		if orig := sp.findEntryLocked(w.OriginEntry); orig != nil {
			wtk = cleanClosedTopicKey(sp.effectiveEntryTopicDisplayLocked(orig))
		}
		if wtk == "" {
			wtk = cleanClosedTopicKey(w.OriginEntry)
		}
	}
	return wtk == key
}

type topicOneShotReleaseCandidate struct {
	ref      workerRef
	topicKey string
	reportAt time.Time
}

type topicReleaseCloseError struct {
	worker string
	err    error
}

func (e *topicReleaseCloseError) Error() string {
	return fmt.Sprintf("release done oneshot %s failed: %v", e.worker, e.err)
}

func (e *topicReleaseCloseError) Unwrap() error { return e.err }

type topicReleasePersistError struct {
	worker string
	err    error
}

func (e *topicReleasePersistError) Error() string {
	return fmt.Sprintf("persist hibernation state for %s failed: %v", e.worker, e.err)
}

func (e *topicReleasePersistError) Unwrap() error { return e.err }

// releasableDoneOneShotLocked captures quiescent oneshot candidates in the
// topic that already submitted a current, non-BLOCKED completion report and
// are eligible for lossless hibernation before closing. Each candidate binds
// workerRef, reportAt, and topicKey so concurrent replacement, topic moves, or
// new reports are rejected atomically.
func (sp *Super) releasableDoneOneShotLocked(key string) []topicOneShotReleaseCandidate {
	if sp == nil || sp.st == nil || key == "" {
		return nil
	}
	var cands []topicOneShotReleaseCandidate
	for _, w := range sp.st.Workers {
		if w == nil || isHubSystemName(w.Name) || w.Ended || w.Stopped || w.Hibernating || !w.OneShot || w.Keep {
			continue
		}
		if w.PaneID == "" || w.WorkspaceID == "" || sp.workerStopLocked(w) != nil || sp.isWorkerSpawningLocked(w) || sp.gc.closing[w.Name] != nil {
			continue
		}
		switch w.Status {
		case workerStatusWaiting, workerStatusIdle, workerStatusDone:
		default:
			continue
		}
		if !sp.topicWorkerBelongsToKeyLocked(w, key) {
			continue
		}
		if !sp.oneShotWaitingReportCurrentLocked(w, w.ReportAt, isHubLocalPane(w.PaneID)) || sp.workerHasQueuedTriggerLocked(w.Name) {
			continue
		}
		cands = append(cands, topicOneShotReleaseCandidate{
			ref:      sp.workerRefLocked(w),
			topicKey: key,
			reportAt: w.ReportAt,
		})
	}
	slices.SortFunc(cands, func(a, b topicOneShotReleaseCandidate) int {
		return strings.Compare(a.ref.name, b.ref.name)
	})
	return cands
}

func (sp *Super) verifyTopicOneShotReleaseLocked(cand topicOneShotReleaseCandidate, allowOwnClosing, ignoreScreenWorked bool) (*Worker, bool) {
	if sp == nil || sp.st == nil || cand.ref.name == "" || cand.topicKey == "" || cand.reportAt.IsZero() {
		return nil, false
	}
	w := sp.activeWorkerForRefLocked(cand.ref)
	if w == nil || isHubSystemName(w.Name) || !w.OneShot || w.Keep ||
		w.PaneID == "" || w.WorkspaceID == "" ||
		sp.workerStopLocked(w) != nil || sp.isWorkerSpawningLocked(w) {
		return nil, false
	}
	if !allowOwnClosing && sp.gc.closing[w.Name] != nil {
		return nil, false
	}
	switch w.Status {
	case workerStatusWaiting, workerStatusIdle, workerStatusDone:
	default:
		return nil, false
	}
	if !sp.topicWorkerBelongsToKeyLocked(w, cand.topicKey) {
		return nil, false
	}
	if !sp.oneShotWaitingReportCurrentLocked(w, cand.reportAt, ignoreScreenWorked) || sp.workerHasQueuedTriggerLocked(w.Name) {
		return nil, false
	}
	return w, true
}

// releaseDoneOneShotForTopic performs a rejectable, rollbackable, lossless
// hibernation for one reported-done oneshot candidate. It never sends Esc or
// clears queued triggers; any active work, timeout, cancellation, missing
// session, multi-pane workspace, identity/topic drift, or probe uncertainty
// leaves the worker untouched.
func (sp *Super) releaseDoneOneShotForTopic(ctx context.Context, cand topicOneShotReleaseCandidate) (bool, error) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	name := cand.ref.name
	localPane := isHubLocalPane(cand.ref.paneID)

	sp.mu.Lock()
	w, ok := sp.verifyTopicOneShotReleaseLocked(cand, false, localPane)
	if !ok {
		sp.mu.Unlock()
		return false, nil
	}
	if sp.gc.closing == nil {
		sp.gc.closing, sp.gc.closingPane = map[string]*Worker{}, map[string]*Worker{}
	}
	sp.gc.closing[name], sp.gc.closingPane[w.PaneID] = w, w
	wkCopy := *cloneWorker(w)
	base := sp.workerBaseline[name]
	turnAt := sp.workerTurnAt[name]
	cfg := stopTimingsFor(sp)
	now := sp.now()
	sp.mu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, max(cfg.maxWait, 0)+workerGCCloseTimeout)
	defer func() {
		cancel()
		sp.mu.Lock()
		if cur := sp.gc.closing[name]; cur != nil && cur.generation == cand.ref.generation {
			delete(sp.gc.closing, name)
		}
		if cur := sp.gc.closingPane[wkCopy.PaneID]; cur != nil && cur.generation == cand.ref.generation {
			delete(sp.gc.closingPane, wkCopy.PaneID)
		}
		sp.mu.Unlock()
	}()

	// For a fresh report, allow the closing assistant reply to drain cleanly;
	// on timeout, blocked dialog, or cancel, keep the worker alive (never Esc).
	if age := now.Sub(cand.reportAt); age <= cfg.freshWindow && age >= -5*time.Second {
		if needInterrupt, persistVeto := sp.s.waitForPostReportDrainResult(cctx, &wkCopy, cfg); cctx.Err() != nil || needInterrupt {
			if persistVeto {
				sp.persistConfirmedPostReportWorkVeto(cand.ref, cand.reportAt)
			}
			return false, nil
		}
		sp.mu.Lock()
		_, stillOK := sp.verifyTopicOneShotReleaseLocked(cand, true, localPane)
		sp.mu.Unlock()
		if !stillOK {
			return false, nil
		}
	}

	attemptSession := strings.TrimSpace(wkCopy.Session)
	liveChk := sp.verifyLivePaneForHibernationCheck(cctx, &wkCopy, attemptSession, false)
	if liveChk.err != nil || !liveChk.ok {
		if liveChk.sessionConflict || liveChk.liveWorked {
			sp.persistConfirmedPostReportWorkVeto(cand.ref, cand.reportAt)
		}
		return false, nil
	}
	if attemptSession == "" && liveChk.observedSession != "" {
		attemptSession = liveChk.observedSession
	}
	sp.mu.Lock()
	_, stillOK := sp.verifyTopicOneShotReleaseLocked(cand, true, localPane)
	sp.mu.Unlock()
	if !stillOK {
		return false, nil
	}

	gcCand := workerGCCandidate{
		workerRef: cand.ref,
		kind:      wkCopy.Kind,
	}
	screen, quiet := sp.workerGCQuietScreen(cctx, gcCand)
	if !quiet {
		if screen != "" {
			wkProbe := cloneWorkerWithSession(&wkCopy, attemptSession)
			if worked, sessConf := sp.confirmScreenPostReportWork(cctx, &wkProbe, base, cand.reportAt, turnAt, screen); worked || sessConf {
				sp.persistConfirmedPostReportWorkVeto(cand.ref, cand.reportAt)
			}
		}
		return false, nil
	}

	sess := strings.TrimSpace(wkCopy.Session)
	if sess == "" {
		var liveWorked, sessConf bool
		sess, liveWorked, sessConf = sp.resolveWorkerSessionForRetireCheck(cctx, &wkCopy)
		if liveWorked || sessConf {
			sp.persistConfirmedPostReportWorkVeto(cand.ref, cand.reportAt)
			return false, nil
		}
		if sess == "" {
			log.Printf("topic release: keeping %s awake (no resumable session id)", name)
			return false, nil
		}
		if attemptSession != "" && sess != attemptSession {
			// Observed two distinct non-empty sessions (A -> B) for the same
			// report during provisional first fill: reject and invalidate.
			sp.persistConfirmedPostReportWorkVeto(cand.ref, cand.reportAt)
			return false, nil
		}
		attemptSession = sess
	}

	wkProbe := cloneWorkerWithSession(&wkCopy, attemptSession)
	ev := sp.checkPostReportEvidence(cctx, &wkProbe, base, cand.reportAt, turnAt, screen)
	var prevTx *postReportTxSnapshot
	if ev.hasReliableTx {
		snap := ev.txSnap
		prevTx = &snap
	}
	if !ev.clear {
		if ev.confirmedWork || ev.sessionConflict {
			sp.persistConfirmedPostReportWorkVeto(cand.ref, cand.reportAt)
		}
		return false, nil
	}
	txConfirmedIdle := ev.txConfirmedIdle

	// Phase 1: re-verify under sp.mu, persist Hibernating=true while keeping
	// `waiting` intact so any post-flush veto rolls back cleanly.
	sp.mu.Lock()
	w, ok = sp.verifyTopicOneShotReleaseLocked(cand, true, txConfirmedIdle)
	if !ok || cctx.Err() != nil {
		sp.mu.Unlock()
		return false, nil
	}
	if w.Session == "" && sp.sessionOwnedByOtherWorkerLocked(workerMachineID(w), w.Kind, attemptSession, w.Name) {
		sp.mu.Unlock()
		return false, nil
	}
	sp.cancelWorkerOneShotRetireLocked(w.Name)
	origSession := w.Session
	if !sp.beginWorkerHibernationLocked(w, attemptSession, false) {
		sp.mu.Unlock()
		return false, nil
	}
	hibRef := sp.workerRefLocked(w)
	wkCopy = cloneWorkerWithSession(w, "")
	provisionalSession := origSession == "" && wkCopy.Session != ""
	sp.changedLocked()
	hasDB := sp.db != nil
	sp.mu.Unlock()
	preCloseAbort := func(sessionConflict, confirmedWork bool) workerHibernationAbortOpts {
		opts := workerHibernationAbortOpts{
			revert:         true,
			restoreSession: provisionalSession,
			prevSession:    origSession,
		}
		if (sessionConflict || confirmedWork) && !cand.reportAt.IsZero() {
			opts.invalidateReportAt = cand.reportAt
		}
		return opts
	}
	if hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("topic release: aborting hibernate for %s (phase 1 persist failed): %v", name, err)
			sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(false, false), sp.now())
			return false, &topicReleasePersistError{worker: name, err: err}
		}
	}

	// Post-flush re-check: verify live pane, single-pane workspace, identity/
	// session, footer/process quietness, post-report transcript/screen evidence,
	// and in-memory state before closing.
	if cctx.Err() != nil {
		sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(false, false), sp.now())
		return false, nil
	}
	if liveChk := sp.verifyLivePaneForHibernationCheck(cctx, &wkCopy, wkCopy.Session, false); liveChk.err != nil || !liveChk.ok {
		sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(liveChk.sessionConflict, liveChk.liveWorked), sp.now())
		return false, nil
	}
	screen, quiet = sp.workerGCQuietScreen(cctx, gcCand)
	if !quiet {
		worked, sessConf := sp.confirmScreenPostReportWork(cctx, &wkCopy, base, cand.reportAt, turnAt, screen)
		sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(sessConf, worked), sp.now())
		return false, nil
	}
	ev = sp.checkPostReportEvidenceWithPrev(cctx, &wkCopy, base, cand.reportAt, turnAt, screen, prevTx)
	txConfirmedIdle = ev.txConfirmedIdle
	if !ev.clear {
		sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(ev.sessionConflict, ev.confirmedWork), sp.now())
		return false, nil
	}
	sp.mu.Lock()
	cur := sp.workerForRefLocked(hibRef)
	stillReady := cur != nil && cur.Hibernating && !cur.Stopped && !cur.Ended &&
		cur.OneShot && !cur.Keep &&
		sp.topicWorkerBelongsToKeyLocked(cur, cand.topicKey) &&
		sp.oneShotWaitingReportCurrentLocked(cur, cand.reportAt, txConfirmedIdle) &&
		!sp.workerHasQueuedTriggerLocked(cur.Name) &&
		cctx.Err() == nil
	if stillReady {
		stillReady = sp.enterIrreversibleCloseLocked(wkCopy.PaneID)
	}
	if stillReady {
		cur.HibernationClosePending = true
		sp.changedLocked()
	}
	sp.mu.Unlock()
	if !stillReady {
		sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(false, false), sp.now())
		return false, nil
	}
	defer sp.leaveIrreversibleClose(wkCopy.PaneID)
	if hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("topic release: aborting hibernate for %s (close-pending persist failed): %v", name, err)
			sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(false, false), sp.now())
			return false, &topicReleasePersistError{worker: name, err: err}
		}
	}

	// Phase 2: close herdr workspace losslessly (preserves Session & transcript,
	// never marks Stopped or Aborted, never discards queued triggers).
	if closeErr := sp.s.herdr.Call(cctx, "workspace.close", map[string]any{"workspace_id": wkCopy.WorkspaceID}, nil); closeErr != nil && !isHerdrNotFoundErr(closeErr) {
		var he *HerdrError
		if errors.As(closeErr, &he) {
			sp.abortWorkerHibernationWithOpts(hibRef, preCloseAbort(false, false), sp.now())
		} else {
			sp.markClosePending(hibRef, wkCopy.PaneID)
			sp.abortWorkerHibernation(hibRef, false, sp.now())
		}
		return false, &topicReleaseCloseError{worker: name, err: closeErr}
	}
	if !sp.finalizeHibernatedWorker(hibRef, "关闭话题自动休眠", false, sp.now()) {
		return false, nil
	}
	return true, nil
}

// ReleaseDoneOneShotsForTopic losslessly hibernates the quiescent reported-done
// oneshot workers belonging to topic. Each release preserves completion
// semantics (Aborted=false), session, and transcript (resumable via
// `collie spawn --resume`). Workers that are still active, blocked, missing a
// session, multi-pane, replaced, moved, or have new reports/triggers are left
// untouched.
func (s *Server) ReleaseDoneOneShotsForTopic(ctx context.Context, topic string) ([]string, error) {
	if s == nil || s.sup == nil {
		return nil, errors.New("super unavailable")
	}
	key := cleanClosedTopicKey(topic)
	if key == "" {
		return nil, errTopicRequired
	}
	s.sup.mu.Lock()
	cands := s.sup.releasableDoneOneShotLocked(key)
	s.sup.mu.Unlock()
	var released []string
	for _, cand := range cands {
		ok, err := s.sup.releaseDoneOneShotForTopic(ctx, cand)
		if err != nil {
			return released, err
		}
		if ok {
			released = append(released, cand.ref.name)
		}
	}
	return released, nil
}

func (sp *Super) latestTopicEntryIDInMemoryLocked(key, display string) string {
	var latestID string
	matchByRoot := isValidEntryID(display)
	for _, e := range sp.st.Entries {
		if !entryInThread(e, mainThread) || (e.Role != "user" && e.Role != "collie") {
			continue
		}
		if cleanClosedTopicKey(sp.effectiveEntryTopicDisplayLocked(e)) == key ||
			(matchByRoot && (strings.EqualFold(e.ID, display) || sp.isLinkedToEntryLocked(e.ID, display))) {
			latestID = maxEntryID(latestID, e.ID)
		}
	}
	return latestID
}

func queryTopicLatestChatEntryID(ctx context.Context, db *sql.DB, spellings []string) (string, error) {
	if db == nil || len(spellings) == 0 {
		return "", nil
	}
	ph := strings.Repeat("?,", len(spellings)-1) + "?"
	args := make([]any, 0, len(spellings)*2)
	for _, s := range spellings {
		args = append(args, s)
	}
	for _, s := range spellings {
		args = append(args, s)
	}
	q := `SELECT id FROM (
		SELECT id, n FROM entries INDEXED BY entries_topic_at
			WHERE topic IS NOT NULL AND topic IN (` + ph + `)
			  AND thread IN ('','chat:main') AND json_valid(data)
			  AND json_extract(data,'$.role') IN ('user','collie')
		UNION ALL
		SELECT id, n FROM entries INDEXED BY entries_topic_null
			WHERE topic IS NULL AND json_valid(data)
			  AND json_extract(data,'$.topic') IN (` + ph + `)
			  AND thread IN ('','chat:main')
			  AND json_extract(data,'$.role') IN ('user','collie')
	) ORDER BY n DESC LIMIT 1`
	var id string
	if err := db.QueryRowContext(ctx, q, args...).Scan(&id); err != nil && err != sql.ErrNoRows {
		return "", err
	}
	return id, nil
}

// SetTopicClosed marks a topic closed (recording its latest entry_id) or
// reopens it in kv.closed_topics, isomorphic to PinTopic. Closing refuses
// topics with active workers or waiting timers and never modifies memory/tasks/*.md.
func (sp *Super) SetTopicClosed(ctx context.Context, topic string, closed bool) (topicCloseResult, error) {
	display := cleanPinnedTopicName(topic)
	key := cleanClosedTopicKey(topic)
	if display == "" || key == "" {
		return topicCloseResult{}, errTopicRequired
	}
	if sp == nil {
		return topicCloseResult{}, errors.New("super unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	sp.flushMu.Lock()
	defer sp.flushMu.Unlock()

	if !closed {
		sp.mu.Lock()
		if sp.st == nil {
			sp.mu.Unlock()
			return topicCloseResult{}, errors.New("state unavailable")
		}
		cur := normalizeClosedTopics(sp.st.ClosedTopics)
		if _, ok := cur[key]; !ok {
			sp.mu.Unlock()
			return topicCloseResult{OK: true, Topic: display, Closed: false, Changed: false}, nil
		}
		next := maps.Clone(cur)
		delete(next, key)
		if sp.db == nil {
			sp.st.ClosedTopics = next
			sp.changedLocked()
			sp.mu.Unlock()
			return topicCloseResult{OK: true, Topic: display, Closed: false, Changed: true}, nil
		}
		sp.mu.Unlock()

		err := sp.flushLocked(true, func(snap *State) {
			snap.ClosedTopics = cloneStringMap(next)
		}, func() {
			sp.st.ClosedTopics = cloneStringMap(next)
			sp.dirtyGen++
			sp.broadcastSSELocked()
		})
		if err != nil {
			return topicCloseResult{}, err
		}
		return topicCloseResult{OK: true, Topic: display, Closed: false, Changed: true}, nil
	}

	// Close path: verify no active work, resolve latest entry_id (RAM + cold SQLite).
	sp.mu.Lock()
	if sp.st == nil {
		sp.mu.Unlock()
		return topicCloseResult{}, errors.New("state unavailable")
	}
	if blocker := sp.activeTopicBlockerLocked(key); blocker != "" {
		sp.mu.Unlock()
		return topicCloseResult{}, fmt.Errorf("%w: %s on %q", errTopicHasActiveWork, blocker, display)
	}
	latestID := sp.latestTopicEntryIDInMemoryLocked(key, display)
	rdb := sp.readDB()
	sp.mu.Unlock()

	if rdb != nil {
		if spellings, err := topicSpellings(ctx, rdb, key); err == nil && len(spellings) > 0 {
			if coldID, err := queryTopicLatestChatEntryID(ctx, rdb, spellings); err == nil {
				latestID = maxEntryID(latestID, coldID)
			}
		}
		if latestID == "" && isValidEntryID(display) {
			latestID = normalizeEntryIDToken(display)
		}
	}

	sp.mu.Lock()
	if blocker := sp.activeTopicBlockerLocked(key); blocker != "" {
		sp.mu.Unlock()
		return topicCloseResult{}, fmt.Errorf("%w: %s on %q", errTopicHasActiveWork, blocker, display)
	}
	latestID = maxEntryID(latestID, sp.latestTopicEntryIDInMemoryLocked(key, display))
	cur := normalizeClosedTopics(sp.st.ClosedTopics)
	if prev, ok := cur[key]; ok && prev == latestID {
		sp.mu.Unlock()
		return topicCloseResult{OK: true, Topic: display, Closed: true, EntryID: latestID, Changed: false}, nil
	}
	next := maps.Clone(cur)
	next[key] = latestID
	next = normalizeClosedTopics(next)
	if sp.db == nil {
		sp.st.ClosedTopics = next
		sp.changedLocked()
		sp.mu.Unlock()
		return topicCloseResult{OK: true, Topic: display, Closed: true, EntryID: latestID, Changed: true}, nil
	}
	sp.mu.Unlock()

	err := sp.flushLocked(true, func(snap *State) {
		snap.ClosedTopics = cloneStringMap(next)
	}, func() {
		sp.st.ClosedTopics = cloneStringMap(next)
		sp.dirtyGen++
		sp.broadcastSSELocked()
	})
	if err != nil {
		return topicCloseResult{}, err
	}
	return topicCloseResult{OK: true, Topic: display, Closed: true, EntryID: latestID, Changed: true}, nil
}

// recallSnapshot builds the objective topic + 7d-pending + open-task projection
// via topicsCache and the read-only WAL pool (zero SQLite queries on cache hit).
// Shared by `collie topic ls --live` and `stale_follow`.
func (sp *Super) recallSnapshot(ctx context.Context, now time.Time) ([]SuperTopicView, []PendingItem, []topicTaskRef, map[string]bool) {
	if sp == nil {
		return nil, nil, nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = sp.now()
	}
	tasksSig := memoryTasksDirSig(sp.memDir())
	taskRefs := sp.topicTaskRefs(tasksSig)

	sp.mu.Lock()
	if sp.st == nil {
		sp.mu.Unlock()
		return nil, nil, taskRefs, nil
	}
	messageState, cachedEntries := sp.snapshotMessagesLocked()
	topicsRevision := sp.topicRevisionLocked()
	activity := make(map[string]string, len(sp.st.Workers))
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && !w.Stopped && !w.Hibernating {
			activity[w.Name] = w.Status
		}
	}
	sp.mu.Unlock()

	h := indexHistory(messageState, cachedEntries)
	groups, pending7d := sp.topicGroupsAndPending7d(ctx, messageState, topicsRevision, h, now, taskRefs, tasksSig)
	if len(pending7d) > 0 && len(messageState.Dismissed) > 0 {
		pending7d = slices.DeleteFunc(slices.Clone(pending7d), func(p PendingItem) bool {
			return messageState.Dismissed[p.ID]
		})
	}
	progress := sp.topicTaskProgress(ctx, taskRefs, groups, h)
	topics, threads := projectTopicsWithBusy(groups, now, messageState, pending7d, topicBusyMap{}, activity, progress)
	all := make([]SuperTopicView, 0, len(topics)+len(threads))
	all = append(all, topics...)
	all = append(all, threads...)
	matchedTasks := map[string]bool{}
	for _, p := range progress {
		if p != nil && p.TaskID != "" {
			matchedTasks[p.TaskID] = true
		}
	}
	return all, pending7d, taskRefs, matchedTasks
}

func liveTopicSignalsAndRank(g SuperTopicView, now time.Time) ([]string, int) {
	if g.Closed {
		return nil, 99
	}
	var sigs []string
	rank := 99
	note := func(sig string, r int) {
		sigs = append(sigs, sig)
		if r < rank {
			rank = r
		}
	}
	if g.Stuck {
		note("stuck", 0)
	}
	if g.PendingKind == "opt" {
		note("pending:opt", 1)
	} else if g.PendingKind == "check" {
		note("pending:check", 2)
	}
	if len(g.ActiveWorkers) > 0 {
		note("worker", 3)
	}
	if g.HasWaitingTimer {
		note("waiting", 4)
	}
	if g.Progress != nil {
		note("task", 5)
	}
	if g.Pinned {
		note("pinned", 6)
	}
	if g.Unread {
		note("unread", 7)
	}
	if g.Topic != "" && !g.LatestAt.IsZero() && now.Sub(g.LatestAt) <= superTopicsRecallWindow {
		note("recent_14d", 8)
	}
	return sigs, rank
}

func (sp *Super) listLiveTopics(ctx context.Context, limit int) topicLiveResult {
	now := sp.now()
	all, _, taskRefs, matchedTasks := sp.recallSnapshot(ctx, now)
	type rankedItem struct {
		item liveTopicItem
		rank int
	}
	var ranked []rankedItem
	for _, g := range all {
		sigs, rank := liveTopicSignalsAndRank(g, now)
		if len(sigs) == 0 {
			continue
		}
		it := liveTopicItem{
			Topic:         g.Topic,
			Title:         firstNonEmpty(g.Topic, g.Title),
			RootID:        g.RootID,
			LatestID:      g.LatestID,
			FocusID:       firstNonEmpty(g.FocusID, g.LatestID, g.RootID),
			LatestRole:    g.LatestRole,
			Pinned:        g.Pinned,
			Unread:        g.Unread,
			Stuck:         g.Stuck,
			PendingKind:   g.PendingKind,
			PendingIDs:    slices.Clone(g.PendingIDs),
			ActiveWorkers: slices.Clone(g.ActiveWorkers),
			WaitingNext:   g.WaitingTimerNextRun,
			Signals:       sigs,
			Preview:       g.Preview,
		}
		if !g.LatestAt.IsZero() {
			at := g.LatestAt.UTC()
			it.LatestAt = &at
		}
		if g.Progress != nil {
			it.TaskID = g.Progress.TaskID
			if g.Progress.Total > 0 {
				it.TaskProgress = fmt.Sprintf("%d/%d", g.Progress.Done, g.Progress.Total)
			}
		}
		ranked = append(ranked, rankedItem{item: it, rank: rank})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].rank != ranked[j].rank {
			return ranked[i].rank < ranked[j].rank
		}
		a, b := ranked[i].item, ranked[j].item
		if a.LatestAt != nil && b.LatestAt != nil && !a.LatestAt.Equal(*b.LatestAt) {
			return a.LatestAt.After(*b.LatestAt)
		}
		if (a.LatestAt == nil) != (b.LatestAt == nil) {
			return a.LatestAt != nil
		}
		return idNum(a.LatestID) > idNum(b.LatestID)
	})
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	live := make([]liveTopicItem, len(ranked))
	for i, r := range ranked {
		live[i] = r.item
	}
	var unlinked []liveTaskItem
	for _, ref := range taskRefs {
		if matchedTasks[ref.progress.TaskID] {
			continue
		}
		tItem := liveTaskItem{
			TaskID:    ref.progress.TaskID,
			File:      ref.file,
			Title:     ref.titleDisplay,
			Topic:     ref.topicDisplay,
			UpdatedAt: ref.mod.UTC(),
		}
		if ref.progress.Total > 0 {
			tItem.Progress = fmt.Sprintf("%d/%d", ref.progress.Done, ref.progress.Total)
		}
		unlinked = append(unlinked, tItem)
	}
	return topicLiveResult{Live: live, UnlinkedTasks: unlinked}
}
