package agent

import (
	"math/rand"
	"reflect"
	"testing"
	"time"
)

func randRecord(r *rand.Rand) TaskRecord {
	return TaskRecord{
		Task: Task{ID: "t", Kind: "k", Work: 1}, State: TaskState(r.Intn(4)), Epoch: r.Intn(3),
		Claimant: string(rune('a' + r.Intn(3))), Bid: float64(r.Intn(3)), Beat: r.Intn(3), Result: string(rune('x' + r.Intn(2))),
	}
}

// Replicas must converge whatever order and however often records arrive.
func TestBoardMergeConvergesInAnyOrder(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	now := time.Unix(1e6, 0)
	for trial := 0; trial < 2000; trial++ {
		recs := make([]TaskRecord, 6)
		for i := range recs {
			recs[i] = randRecord(r)
		}
		var want TaskRecord
		for order := 0; order < 4; order++ {
			b := New("n", nil, time.Second).WithTasks(0, 1, nil).Board
			for _, i := range r.Perm(len(recs)) {
				b.merge(recs[i], now)
				b.merge(recs[r.Intn(len(recs))], now) // duplicates and repeats
			}
			for _, rec := range recs {
				b.merge(rec, now)
			}
			got, _ := b.Record("t")
			if order == 0 {
				want = got
			} else if !reflect.DeepEqual(got, want) {
				t.Fatalf("replicas diverged: %+v vs %+v", got, want)
			}
		}
	}
}

func TestFinishedWorkIsNeverUndone(t *testing.T) {
	now := time.Unix(1e6, 0)
	b := New("n", nil, time.Second).WithTasks(0, 1, nil).Board
	b.merge(TaskRecord{Task: Task{ID: "t"}, State: TaskDone, Claimant: "a"}, now)
	b.merge(TaskRecord{Task: Task{ID: "t"}, State: TaskClaimed, Claimant: "b", Epoch: 99}, now)
	if r, _ := b.Record("t"); r.State != TaskDone {
		t.Fatalf("a later claim reopened finished work: %+v", r)
	}
}

func TestRetiredTaskIsNotRevivedByALatePeer(t *testing.T) {
	a := plannerTestAgent("self").WithTasks(0, 1, nil)
	now := time.Unix(1e6, 0)
	a.Board.merge(TaskRecord{Task: Task{ID: "t"}, State: TaskDone, Claimant: "x"}, now)
	a.stepTasks(now.Add(taskRetention + time.Second))
	if _, ok := a.Board.Record("t"); ok {
		t.Fatal("finished task was not retired")
	}
	a.Board.merge(TaskRecord{Task: Task{ID: "t"}, State: TaskOpen}, now)
	if _, ok := a.Board.Record("t"); ok {
		t.Fatal("a peer that missed the result brought the task back")
	}
}

func TestMalformedTaskRecordsAreRejected(t *testing.T) {
	b := New("n", nil, time.Second).WithTasks(0, 1, nil).Board
	nan := 0.0
	nan /= nan
	for _, r := range []TaskRecord{{}, {Task: Task{ID: "t", Work: -1}}, {Task: Task{ID: "t", Work: nan}}, {Task: Task{ID: "t"}, State: 9}, {Task: Task{ID: "t"}, State: -1}} {
		if b.merge(r, time.Unix(1, 0)) {
			t.Errorf("accepted %+v", r)
		}
	}
}
