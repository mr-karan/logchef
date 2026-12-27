package storetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/jobs"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// LeaseHooks end a job lease or a delivery reservation on the database clock,
// which the store interface cannot. A test holds a lease long enough to stay
// current however slowly it runs, then ends it with a hook instead of
// sleeping past a short lease. Each backend's conformance test implements
// them with raw SQL.
type LeaseHooks struct {
	// ExpireJobLease moves the job's lease_expires_at into the past.
	ExpireJobLease func(ctx context.Context, id int64) error
	// ExpireDeliveryReservation moves the delivery's reserved_until into the
	// past.
	ExpireDeliveryReservation func(ctx context.Context, id int64) error
}

// heldLease is a lease that a test takes and does not end. It outlasts any
// test binary's timeout, so it stays current however slowly the test runs,
// until a LeaseHooks call ends it.
const heldLease = time.Hour

// RunJobs exercises the JobStore contract and the job runner's guarantees
// against one database. open must return a new store on the same database
// each time, like a separate replica. rowLocks says the backend locks rows
// (Postgres), so a claim skips a held job instead of waiting for the writer.
func RunJobs(t *testing.T, open Opener, rowLocks bool, hooks LeaseHooks) {
	t.Run("Definitions", func(t *testing.T) { testJobDefinitions(t, open(t)) })
	t.Run("KickAndDelete", func(t *testing.T) { testJobKickAndDelete(t, open(t)) })
	t.Run("TwoRunnersClaimDisjoint", func(t *testing.T) { testTwoRunnersClaimDisjoint(t, open(t), open(t)) })
	t.Run("TakeoverAfterNewerClaimCommits", func(t *testing.T) { testTakeoverClaimFirst(t, open(t), open(t), hooks) })
	t.Run("TakeoverWhileHoldIsOpen", func(t *testing.T) { testTakeoverHoldFirst(t, open(t), open(t), rowLocks, hooks) })
	t.Run("ScheduleChangeDuringRun", func(t *testing.T) { testScheduleChangeDuringRun(t, open(t)) })
	t.Run("CronFirstRun", func(t *testing.T) { testCronFirstRun(t, open(t)) })
	t.Run("ClaimSlowJobs", func(t *testing.T) { testClaimSlowJobs(t, open(t), open(t)) })
}

// testClaimSlowJobs checks that a claim by any replica sorts a job by how long
// its last finished run took, and the order of the slow ones.
func testClaimSlowJobs(t *testing.T, a, b store.Store) {
	ctx := context.Background()
	add := func(key string) {
		upsertJob(t, a, jobs.Spec{Kind: "lanes", Key: key, Schedule: jobs.Every(time.Hour), Misfire: jobs.RunOnce, Enabled: true})
	}
	// try claims one job of the lane, or returns nil.
	try := func(claim func(context.Context, string, string, time.Duration, int, time.Duration) ([]*models.ScheduledJob, error), slowAfter time.Duration) *models.ScheduledJob {
		t.Helper()
		got, err := claim(ctx, "lanes", "owner-b", heldLease, 1, slowAfter)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 {
			return nil
		}
		return got[0]
	}
	// finish ends the run and leaves the job due since its last due time.
	finish := func(job *models.ScheduledJob, status string) {
		t.Helper()
		if done, err := a.FinishJob(ctx, job.ID, job.LeaseToken, models.JobRunResult{ScheduleKind: job.ScheduleKind, ScheduleExpr: job.ScheduleExpr, Timezone: job.Timezone, NextRunAt: job.NextRunAt, Status: status}); err != nil || !done {
			t.Fatalf("FinishJob = %v, %v", done, err)
		}
	}
	const slowAfter = 20 * time.Millisecond

	add("stopped")
	stopped := try(b.ClaimJobs, slowAfter)
	add("hangs")
	if try(b.ClaimSlowJobs, slowAfter) != nil {
		t.Error("a job that never ran counts as slow")
	}
	hangs := try(b.ClaimJobs, slowAfter)
	if hangs == nil {
		t.Fatal("neither claim takes a job that never ran")
	}
	time.Sleep(300 * time.Millisecond)
	add("hiccup") // due 300 ms later, its run 270 ms shorter
	hiccup := try(b.ClaimJobs, slowAfter)
	time.Sleep(30 * time.Millisecond)
	finish(hiccup, "ok")
	finish(stopped, "lost")
	finish(hangs, "ok")

	if job := try(b.ClaimJobs, slowAfter); job != nil {
		t.Errorf("ClaimJobs took %s, whose last run was slow", job.Key)
	}
	if job := try(b.ClaimSlowJobs, time.Hour); job != nil {
		t.Errorf("ClaimSlowJobs took %s, whose last run was shorter than slowAfter", job.Key)
	}
	var order []string
	for range 3 {
		job := try(b.ClaimSlowJobs, slowAfter)
		if job == nil {
			t.Fatalf("slow claims = %v, then nothing; want three", order)
		}
		order = append(order, job.Key)
		if job.Key == "hiccup" {
			hiccup = job
		}
	}
	if want := []string{"hiccup", "hangs", "stopped"}; !slices.Equal(order, want) {
		t.Errorf("slow claims = %v, want %v", order, want)
	}
	finish(hiccup, "ok")
	if job := try(b.ClaimJobs, time.Hour); job == nil || job.Key != "hiccup" {
		t.Errorf("ClaimJobs = %v, want hiccup back after a quick run", job)
	}
}

// testCronFirstRun checks that a cron job, new or with a changed schedule,
// is first due at its next occurrence rather than now, and that an update
// without a schedule change keeps the due time.
func testCronFirstRun(t *testing.T, s store.Store) {
	ctx := context.Background()
	daily := mustCron(t, "30 9 * * *", "Asia/Kolkata")
	spec := jobs.Spec{Kind: "cron-first", Key: "a", Schedule: daily, Misfire: jobs.Skip, Grace: time.Hour, Enabled: true}
	before := time.Now()
	upsertJob(t, s, spec)
	created := mustGetJob(t, s, "cron-first", "a")
	if want := daily.Next(before); !created.NextRunAt.Equal(want) {
		t.Fatalf("new cron job next_run_at = %v, want the next occurrence %v", created.NextRunAt, want)
	}
	if created.ScheduleKind != "cron" || created.ScheduleExpr != "30 9 * * *" || created.Timezone != "Asia/Kolkata" {
		t.Errorf("stored schedule = %q %q %q", created.ScheduleKind, created.ScheduleExpr, created.Timezone)
	}
	if got, err := s.ClaimJobs(ctx, "cron-first", "owner-a", time.Minute, 10, 0); err != nil || len(got) != 0 {
		t.Errorf("claimed a cron job before its first occurrence: %v, %v", got, err)
	}

	spec.Enabled = false
	upsertJob(t, s, spec)
	if kept := mustGetJob(t, s, "cron-first", "a"); !kept.NextRunAt.Equal(created.NextRunAt) {
		t.Errorf("an update without a schedule change moved next_run_at to %v", kept.NextRunAt)
	}

	spec.Schedule = mustCron(t, "30 9 * * *", "Europe/Berlin")
	upsertJob(t, s, spec)
	moved := mustGetJob(t, s, "cron-first", "a")
	if want := spec.Schedule.Next(before); !moved.NextRunAt.Equal(want) {
		t.Errorf("a timezone change gave next_run_at %v, want %v", moved.NextRunAt, want)
	}
}

func mustCron(t *testing.T, expr, timezone string) jobs.Schedule {
	t.Helper()
	s, err := jobs.Cron(expr, timezone)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testJobDefinitions(t *testing.T, s store.Store) {
	ctx := context.Background()
	def := models.JobDefinition{Kind: "defs", Key: "a", ScheduleKind: "interval", ScheduleExpr: "60", Timezone: "UTC", Misfire: "run_once", Enabled: true}
	if err := s.UpsertJob(ctx, def, nil); err != nil {
		t.Fatal(err)
	}
	created := mustGetJob(t, s, "defs", "a")
	if created.JobDefinition != def || created.LeaseToken != 0 || created.LeaseOwner != "" || created.LastStatus != "" {
		t.Fatalf("created job = %+v", created)
	}
	if time.Since(created.NextRunAt).Abs() > time.Minute {
		t.Errorf("new job next_run_at = %v, want due now", created.NextRunAt)
	}

	claimed := claimOne(t, s, "defs", "owner-a", time.Minute)
	later := created.NextRunAt.Add(time.Hour).Truncate(time.Millisecond)
	if ok, err := s.FinishJob(ctx, claimed.ID, claimed.LeaseToken, finished(claimed, later)); err != nil || !ok {
		t.Fatalf("FinishJob = %v, %v", ok, err)
	}

	def.Misfire, def.GraceSeconds, def.Enabled = "skip", 30, false
	if err := s.UpsertJob(ctx, def, nil); err != nil {
		t.Fatal(err)
	}
	kept := mustGetJob(t, s, "defs", "a")
	if kept.JobDefinition != def || !kept.NextRunAt.Equal(later) || kept.ID != created.ID || kept.LeaseToken != 1 {
		t.Errorf("an update without a schedule change = %+v, want the definition and next_run_at %v kept", kept, later)
	}
	if got, err := s.ClaimJobs(ctx, "defs", "owner-a", time.Minute, 10, 0); err != nil || len(got) != 0 {
		t.Errorf("claimed a disabled job: %v, %v", got, err)
	}

	def.ScheduleExpr = "120"
	if err := s.UpsertJob(ctx, def, nil); err != nil {
		t.Fatal(err)
	}
	if moved := mustGetJob(t, s, "defs", "a"); !moved.NextRunAt.Before(later) {
		t.Errorf("a schedule change kept next_run_at %v, want due now", moved.NextRunAt)
	}

}

func testJobKickAndDelete(t *testing.T, s store.Store) {
	ctx := context.Background()
	upsertJob(t, s, jobs.Spec{Kind: "kick", Key: "a", Schedule: jobs.Every(time.Hour), Misfire: jobs.RunOnce, Enabled: true})
	claimed := claimOne(t, s, "kick", "owner-a", time.Minute)
	later := claimed.NextRunAt.Add(time.Hour).Truncate(time.Millisecond)
	if ok, err := s.FinishJob(ctx, claimed.ID, claimed.LeaseToken, finished(claimed, later)); err != nil || !ok {
		t.Fatalf("FinishJob = %v, %v", ok, err)
	}
	if err := s.KickJob(ctx, "kick", "a"); err != nil {
		t.Fatal(err)
	}
	if kicked := claimOne(t, s, "kick", "owner-a", time.Minute); kicked.ID != claimed.ID || !kicked.NextRunAt.Before(later) {
		t.Errorf("kicked job = %+v, want it due now", kicked)
	}
	if err := s.KickJob(ctx, "kick", "missing"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("KickJob(missing) = %v, want ErrNotFound", err)
	}
	if err := s.DeleteJob(ctx, "kick", "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteJob(ctx, "kick", "a"); err != nil {
		t.Errorf("deleting a missing job: %v", err)
	}
	if _, err := s.GetJob(ctx, "kick", "a"); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("GetJob after delete = %v, want ErrNotFound", err)
	}
}

// testTwoRunnersClaimDisjoint runs two runners with different owners, each
// on its own connection, over 200 due jobs. No job may be handed to both.
func testTwoRunnersClaimDisjoint(t *testing.T, a, b store.Store) {
	ctx := context.Background()
	const total = 200
	for i := range total {
		upsertJob(t, a, jobs.Spec{Kind: "disjoint", Key: strconv.Itoa(i), Schedule: jobs.Every(time.Hour), Misfire: jobs.RunOnce, Enabled: true})
	}

	var mu sync.Mutex
	runsByJob := map[int64][]string{}
	all := make(chan struct{})
	newRunner := func(s store.Store, name string) *jobs.Runner {
		r := jobs.New(jobs.Options{Store: s, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), PollInterval: 5 * time.Millisecond})
		r.Register(jobs.KindSpec{Kind: "disjoint", Timeout: time.Minute, Concurrency: 4, Handler: func(_ context.Context, job jobs.Job) error {
			mu.Lock()
			defer mu.Unlock()
			runsByJob[job.ID] = append(runsByJob[job.ID], name)
			if len(runsByJob) == total {
				close(all)
			}
			return nil
		}})
		return r
	}
	runnerA, runnerB := newRunner(a, "a"), newRunner(b, "b")
	runnerA.Start(ctx)
	runnerB.Start(ctx)
	select {
	case <-all:
	case <-time.After(60 * time.Second):
		t.Error("not every job ran within 60s")
	}
	// Further polls must not run any job again.
	time.Sleep(50 * time.Millisecond)
	for _, r := range []*jobs.Runner{runnerA, runnerB} {
		stopCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := r.Stop(stopCtx); err != nil {
			t.Errorf("Stop: %v", err)
		}
		cancel()
	}

	mu.Lock()
	defer mu.Unlock()
	perOwner := map[string]int{}
	for id, owners := range runsByJob {
		if len(owners) != 1 {
			t.Errorf("job %d ran %d times, by %v", id, len(owners), owners)
		}
		perOwner[owners[0]]++
	}
	if len(runsByJob) != total {
		t.Errorf("%d jobs ran, want %d", len(runsByJob), total)
	}
	t.Logf("runs per owner: %v", perOwner)
	for i := range total {
		if got := mustGetJob(t, a, "disjoint", strconv.Itoa(i)); got.LeaseToken != 1 {
			t.Errorf("job %d was claimed %d times", got.ID, got.LeaseToken)
		}
	}
}

// testTakeoverClaimFirst: run A holds a job past its lease, run B claims it
// and commits its state, then A's write transaction fails at Hold.
func testTakeoverClaimFirst(t *testing.T, a, b store.Store, hooks LeaseHooks) {
	ctx := context.Background()
	upsertJob(t, a, jobs.Spec{Kind: "takeover-1", Key: "k", Schedule: jobs.Every(time.Minute), Misfire: jobs.RunOnce, Enabled: true})
	runA := claimOne(t, a, "takeover-1", "owner-a", heldLease)
	if got, err := b.ClaimJobs(ctx, "takeover-1", "owner-b", time.Minute, 10, 0); err != nil || len(got) != 0 {
		t.Fatalf("B claimed %v (error %v) inside A's lease", got, err)
	}
	expireJobLease(t, hooks, runA.ID)

	runB := claimOne(t, b, "takeover-1", "owner-b", time.Minute)
	if runB.ID != runA.ID || runB.LeaseToken != runA.LeaseToken+1 {
		t.Fatalf("B claimed %d/%d after A's %d/%d", runB.ID, runB.LeaseToken, runA.ID, runA.LeaseToken)
	}
	if err := writeHeldState(ctx, b, runB, "b"); err != nil {
		t.Fatalf("B's write: %v", err)
	}
	if err := writeHeldState(ctx, a, runA, "a"); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("A's write after B's claim = %v, want ErrLeaseLost", err)
	}
	assertHeldState(t, a, "takeover-1", "b")
	if ok, err := a.FinishJob(ctx, runA.ID, runA.LeaseToken, finished(runA, time.Now())); err != nil || ok {
		t.Errorf("A's completion after B's claim = %v, %v, want no row", ok, err)
	}
	if got := mustGetJob(t, a, "takeover-1", "k"); got.LeaseOwner != "owner-b" {
		t.Errorf("lease owner = %q, want owner-b", got.LeaseOwner)
	}
}

// testTakeoverHoldFirst: run A holds a job past its lease and is inside its
// write transaction after Hold when B tries to claim. B does not get the job
// until A commits; once B holds it, A's next transaction fails at Hold. With
// row locks (Postgres) B's claim returns at once with the other due job; on
// SQLite it waits for A's write lock.
func testTakeoverHoldFirst(t *testing.T, a, b store.Store, rowLocks bool, hooks LeaseHooks) {
	ctx := context.Background()
	upsertJob(t, a, jobs.Spec{Kind: "takeover-2", Key: "held", Schedule: jobs.Every(time.Minute), Misfire: jobs.RunOnce, Enabled: true})
	runA := claimOne(t, a, "takeover-2", "owner-a", heldLease)
	upsertJob(t, a, jobs.Spec{Kind: "takeover-2", Key: "free", Schedule: jobs.Every(time.Minute), Misfire: jobs.RunOnce, Enabled: true})
	expireJobLease(t, hooks, runA.ID)

	claimed := make(chan claimResult, 1)
	var runB *models.ScheduledJob
	err := a.WithTx(ctx, func(tx store.StoreOps) error {
		if err := jobs.Hold(ctx, tx, jobs.Job{ID: runA.ID, LeaseToken: runA.LeaseToken}); err != nil {
			return err
		}
		go func() {
			got, err := b.ClaimJobs(ctx, "takeover-2", "owner-b", time.Minute, 2, 0)
			claimed <- claimResult{got, err}
		}()
		if err := claimDuringHold(claimed, rowLocks); err != nil {
			return err
		}
		return putHeldState(ctx, tx, "takeover-2", "a")
	})
	if err != nil {
		t.Fatalf("A's transaction: %v", err)
	}
	assertHeldState(t, a, "takeover-2", "a")

	if rowLocks {
		runB = claimOne(t, b, "takeover-2", "owner-b", time.Minute)
	} else {
		res := <-claimed
		if res.err != nil || len(res.jobs) != 2 {
			t.Fatalf("the claim that waited for A's commit returned %v, %v; want both jobs", res.jobs, res.err)
		}
		for _, job := range res.jobs {
			if job.Key == "held" {
				runB = job
			}
		}
	}
	if runB == nil || runB.ID != runA.ID || runB.LeaseToken != runA.LeaseToken+1 {
		t.Fatalf("B's claim = %+v, want job %d with token %d", runB, runA.ID, runA.LeaseToken+1)
	}
	if err := writeHeldState(ctx, b, runB, "b"); err != nil {
		t.Fatalf("B's write: %v", err)
	}
	if err := writeHeldState(ctx, a, runA, "a2"); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("A's second write = %v, want ErrLeaseLost", err)
	}
	assertHeldState(t, a, "takeover-2", "b")
}

type claimResult struct {
	jobs []*models.ScheduledJob
	err  error
}

// claimDuringHold checks B's claim while A's Hold is open. With row locks it
// must return at once with only the free job; on SQLite it must still wait.
func claimDuringHold(claimed <-chan claimResult, rowLocks bool) error {
	if rowLocks {
		select {
		case res := <-claimed:
			if res.err != nil {
				return fmt.Errorf("a claim during A's transaction: %w", res.err)
			}
			if len(res.jobs) != 1 || res.jobs[0].Key != "free" {
				return fmt.Errorf("a claim during A's transaction returned %v; want only the free job", res.jobs)
			}
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("a claim during A's transaction waited for A's row lock")
		}
	}
	select {
	case res := <-claimed:
		return fmt.Errorf("a claim returned %v (error %v) while A held the write lock", res.jobs, res.err != nil)
	case <-time.After(300 * time.Millisecond):
		return nil
	}
}

// testScheduleChangeDuringRun: a run that finishes after its job's schedule
// changed records its outcome and releases the lease, and keeps the due time
// the change set.
func testScheduleChangeDuringRun(t *testing.T, s store.Store) {
	ctx := context.Background()
	upsertJob(t, s, jobs.Spec{Kind: "edit", Key: "a", Schedule: jobs.Every(time.Hour), Misfire: jobs.RunOnce, Enabled: true})
	run := claimOne(t, s, "edit", "owner-a", time.Minute)
	upsertJob(t, s, jobs.Spec{Kind: "edit", Key: "a", Schedule: jobs.Every(10 * time.Second), Misfire: jobs.RunOnce, Enabled: true})
	edited := mustGetJob(t, s, "edit", "a")

	ok, err := s.FinishJob(ctx, run.ID, run.LeaseToken, models.JobRunResult{
		ScheduleKind: run.ScheduleKind, ScheduleExpr: run.ScheduleExpr, Timezone: run.Timezone,
		NextRunAt: run.NextRunAt.Add(time.Hour).Truncate(time.Millisecond), Status: "ok",
	})
	if err != nil || !ok {
		t.Fatalf("FinishJob = %v, %v", ok, err)
	}
	got := mustGetJob(t, s, "edit", "a")
	if !got.NextRunAt.Equal(edited.NextRunAt) {
		t.Errorf("the old run moved next_run_at to %v, want the edit's %v", got.NextRunAt, edited.NextRunAt)
	}
	if got.LeaseOwner != "" || got.LastStatus != "ok" || got.ScheduleExpr != "10" {
		t.Errorf("after the old run: owner %q, status %q, schedule %q", got.LeaseOwner, got.LastStatus, got.ScheduleExpr)
	}
}

// --- helpers ---

// finished is an ok outcome under the job's current schedule.
func finished(job *models.ScheduledJob, next time.Time) models.JobRunResult {
	return models.JobRunResult{ScheduleKind: job.ScheduleKind, ScheduleExpr: job.ScheduleExpr, Timezone: job.Timezone, NextRunAt: next, Status: "ok"}
}

func upsertJob(t *testing.T, s store.Store, spec jobs.Spec) {
	t.Helper()
	ctx := context.Background()
	if err := s.WithTx(ctx, func(tx store.StoreOps) error { return jobs.Upsert(ctx, tx, spec) }); err != nil {
		t.Fatal(err)
	}
}

func mustGetJob(t *testing.T, s store.JobStore, kind, key string) *models.ScheduledJob {
	t.Helper()
	job, err := s.GetJob(context.Background(), kind, key)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func claimOne(t *testing.T, s store.JobStore, kind, owner string, lease time.Duration) *models.ScheduledJob {
	t.Helper()
	got, err := s.ClaimJobs(context.Background(), kind, owner, lease, 10, 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("ClaimJobs(%s, %s) = %v, %v; want one job", kind, owner, got, err)
	}
	if got[0].LeaseOwner != owner || got[0].LastStartedAt == nil {
		t.Fatalf("claimed job = %+v", got[0])
	}
	// Both times come from one statement on the database clock.
	if expires := got[0].LeaseExpiresAt; expires == nil || !expires.Equal(got[0].LastStartedAt.Add(lease)) {
		t.Fatalf("lease of the claim at %v ends at %v, want %v later", got[0].LastStartedAt, expires, lease)
	}
	return got[0]
}

func expireJobLease(t *testing.T, hooks LeaseHooks, id int64) {
	t.Helper()
	if err := hooks.ExpireJobLease(context.Background(), id); err != nil {
		t.Fatalf("expire the lease of job %d: %v", id, err)
	}
}

// writeHeldState is a handler's write transaction: Hold, then state.
func writeHeldState(ctx context.Context, s store.Store, run *models.ScheduledJob, value string) error {
	return s.WithTx(ctx, func(tx store.StoreOps) error {
		if err := jobs.Hold(ctx, tx, jobs.Job{ID: run.ID, LeaseToken: run.LeaseToken}); err != nil {
			return err
		}
		return putHeldState(ctx, tx, run.Kind, value)
	})
}

func putHeldState(ctx context.Context, tx store.StoreOps, kind, value string) error {
	return tx.UpsertSetting(ctx, "jobs.test."+kind, value, "string", "server", "takeover test state", false)
}

func assertHeldState(t *testing.T, s store.Store, kind, want string) {
	t.Helper()
	got, err := s.GetSetting(context.Background(), "jobs.test."+kind)
	if err != nil {
		t.Fatal(fmt.Errorf("read state: %w", err))
	}
	if got != want {
		t.Errorf("state = %q, want %q", got, want)
	}
}
