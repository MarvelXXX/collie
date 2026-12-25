package collie

import (
	"encoding/binary"
	"hash/maphash"
	"sort"
	"time"
)

// flushSig is a 64-bit hardware-accelerated in-process content digest paired
// with key lengths via framing so flushCache can detect any mutation to
// persisted Worker, Timer, or Trigger structs without deep-cloning or
// JSON-marshaling thousands of unchanged historical records on every 2s flush.
type flushSig uint64

var flushSigSeed = maphash.MakeSeed()

// workerQuick holds the 4 fields checked by stateSilentlyChangedSinceSnapshot
// so skipped historical workers never need their multi-KB Task/LastReport
// re-hashed a second time after commit.
type workerQuick struct {
	status   string
	session  string
	topic    string
	hasIdle  bool
	idleUnix int64
	idleNano int32
}

func makeWorkerQuick(w *Worker) workerQuick {
	q := workerQuick{
		status:  w.Status,
		session: w.Session,
		topic:   w.Topic,
	}
	if w.IdleSince != nil {
		q.hasIdle = true
		q.idleUnix = w.IdleSince.Unix()
		q.idleNano = int32(w.IdleSince.Nanosecond())
	}
	return q
}

func (q workerQuick) matches(w *Worker) bool {
	if w == nil || w.Status != q.status || w.Session != q.session || w.Topic != q.topic {
		return false
	}
	if !q.hasIdle {
		return w.IdleSince == nil
	}
	return w.IdleSince != nil && w.IdleSince.Unix() == q.idleUnix && int32(w.IdleSince.Nanosecond()) == q.idleNano
}

type flushSigHasher struct {
	h   maphash.Hash
	buf [8]byte
}

func (f *flushSigHasher) reset() {
	f.h.SetSeed(flushSigSeed)
}

func (f *flushSigHasher) sum() flushSig {
	return flushSig(f.h.Sum64())
}

func (f *flushSigHasher) writeUint64(v uint64) {
	binary.LittleEndian.PutUint64(f.buf[:], v)
	_, _ = f.h.Write(f.buf[:])
}

func (f *flushSigHasher) writeInt(v int) {
	f.writeUint64(uint64(int64(v)))
}

func (f *flushSigHasher) writeBool(b bool) {
	if b {
		_ = f.h.WriteByte(1)
	} else {
		_ = f.h.WriteByte(0)
	}
}

func (f *flushSigHasher) writeString(s string) {
	f.writeUint64(uint64(len(s)))
	_, _ = f.h.WriteString(s)
}

func (f *flushSigHasher) writeStrings(ss []string) {
	if ss == nil {
		f.writeUint64(^uint64(0))
		return
	}
	f.writeUint64(uint64(len(ss)))
	for _, s := range ss {
		f.writeString(s)
	}
}

func (f *flushSigHasher) writeTime(t time.Time) {
	if t.IsZero() {
		f.writeBool(false)
		return
	}
	f.writeBool(true)
	f.writeUint64(uint64(t.Unix()))
	f.writeUint64(uint64(t.Nanosecond()))
	_, off := t.Zone()
	f.writeInt(off)
}

func (f *flushSigHasher) writeTimePtr(tp *time.Time) {
	if tp == nil {
		f.writeBool(false)
		return
	}
	f.writeBool(true)
	f.writeTime(*tp)
}

// worker hashes every persisted JSON field of Worker using cleanTopic on Topic
// to match saveStateWithChatDelete's normalization.
func (f *flushSigHasher) worker(w *Worker) flushSig {
	f.reset()
	if w == nil {
		return f.sum()
	}
	f.writeString(w.ID)
	f.writeString(w.Name)
	f.writeString(w.Label)
	f.writeString(w.Kind)
	f.writeString(w.Machine)
	f.writeString(w.Cwd)
	f.writeString(w.Task)
	f.writeString(w.Thread)
	f.writeString(w.PaneID)
	f.writeString(w.WorkspaceID)
	f.writeStrings(w.WorkspaceHistory)
	f.writeString(w.CreatedBy)
	f.writeTime(w.CreatedAt)
	f.writeString(w.Model)
	f.writeString(w.Effort)
	if w.Run == nil {
		f.writeBool(false)
	} else {
		f.writeBool(true)
		f.writeString(w.Run[0])
		f.writeString(w.Run[1])
	}
	f.writeString(w.Status)
	f.writeString(w.Note)
	f.writeString(w.LastError)
	f.writeInt(w.RetryCount)
	f.writeString(w.LastReport)
	f.writeBool(w.TaskClipped)
	f.writeBool(w.LastReportClipped)
	f.writeBool(w.LastErrorClipped)
	f.writeBool(w.NoteClipped)
	f.writeBool(w.AskSilenced)
	f.writeTime(w.ReportAt)
	f.writeString(w.ReportSession)
	f.writeString(w.ReportPaneID)
	f.writeString(w.ReportWorkspaceID)
	f.writeTime(w.ReportInvalidatedAt)
	f.writeBool(w.Ended)
	f.writeTime(w.EndedAt)
	f.writeBool(w.Stopped)
	f.writeBool(w.Aborted)
	f.writeTimePtr(w.IdleSince)
	f.writeBool(w.Hibernating)
	f.writeBool(w.HibernationClosePending)
	f.writeBool(w.PendingTermText)
	f.writeBool(w.StartupFailed)
	f.writeBool(w.Keep)
	f.writeBool(w.OneShot)
	f.writeString(w.OriginEntry)
	f.writeString(cleanTopic(w.Topic))
	f.writeString(w.Session)
	return f.sum()
}

// timer hashes every persisted JSON field of Timer (including Runs).
func (f *flushSigHasher) timer(t *Timer) flushSig {
	f.reset()
	if t == nil {
		return f.sum()
	}
	f.writeString(t.ID)
	f.writeBool(t.Builtin)
	f.writeString(t.Kind)
	f.writeString(t.Spec)
	f.writeString(t.Thread)
	f.writeString(t.Target)
	f.writeString(t.Topic)
	f.writeString(t.Text)
	f.writeString(t.CheckCmd)
	f.writeTime(t.NextRun)
	f.writeTimePtr(t.LastRun)
	f.writeBool(t.Enabled)
	f.writeString(t.Owner)
	f.writeInt(t.FireCount)
	if t.Runs == nil {
		f.writeUint64(^uint64(0))
	} else {
		f.writeUint64(uint64(len(t.Runs)))
		for i := range t.Runs {
			r := &t.Runs[i]
			f.writeString(r.TriggerID)
			f.writeTime(r.FiredAt)
			f.writeTimePtr(r.EndedAt)
			f.writeString(r.Status)
			f.writeString(r.Summary)
			f.writeString(r.EntryID)
			f.writeString(r.Worker)
		}
	}
	f.writeString(t.LastDate)
	f.writeString(t.LastOutcome)
	f.writeTimePtr(t.LastTriggeredAt)
	f.writeStrings(t.StandingKeys)
	return f.sum()
}

// trigger hashes every persisted JSON field of Trigger.
func (f *flushSigHasher) trigger(t *Trigger) flushSig {
	f.reset()
	if t == nil {
		return f.sum()
	}
	f.writeString(t.ID)
	f.writeString(t.Source)
	f.writeString(t.Thread)
	f.writeString(t.From)
	f.writeString(t.SourceLabel)
	f.writeString(t.SourceContext)
	f.writeString(t.Topic)
	f.writeString(t.Text)
	f.writeTime(t.At)
	f.writeString(t.Action)
	f.writeString(t.Status)
	f.writeStrings(t.Targets)
	f.writeString(t.Key)
	f.writeString(t.Ref)
	f.writeString(t.Entry)
	f.writeBool(t.Immediate)
	f.writeString(t.Channel)
	f.writeString(t.ApprovalToken)
	if len(t.Meta) == 0 {
		f.writeUint64(0)
	} else {
		keys := make([]string, 0, len(t.Meta))
		for k := range t.Meta {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		f.writeUint64(uint64(len(keys)))
		for _, k := range keys {
			f.writeString(k)
			f.writeString(t.Meta[k])
		}
	}
	return f.sum()
}

// flushStateDelta records metadata for a filtered flush snapshot where
// unchanged historical workers/timers/triggers were skipped instead of deep-cloned.
type flushStateDelta struct {
	totalWorkers  int
	totalTimers   int
	totalTriggers int
	// topicAggs holds the merged worker+entry topic aggregates computed without
	// re-scanning unchanged workers; saveStateWithChatDelete converts only
	// changed aggregates into searchDocs outside Super.mu.
	topicAggs map[string]*topicAgg
}
