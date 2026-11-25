package instance

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"vst-browser-demo/internal/gateway/worker"
	"vst-browser-demo/internal/provision"
)

type renewCall struct {
	ids   []string
	until time.Time
}

type fakeProvisioner struct {
	mu sync.Mutex

	launches     []provision.LaunchRequest
	launchOut    []provision.Instance
	launchErr    error
	starts       [][]string
	startErr     error
	hibernations [][]string
	hibernateErr error
	terminated   [][]string
	renewals     []renewCall
	renewErr     error
	listOut      []provision.Instance
	closed       bool
	launchSignal chan struct{}
	startSignal  chan struct{}
}

func newFakeProvisioner() *fakeProvisioner {
	return &fakeProvisioner{
		launchSignal: make(chan struct{}, 16),
		startSignal:  make(chan struct{}, 16),
	}
}

func (p *fakeProvisioner) Launch(_ context.Context, request provision.LaunchRequest) ([]provision.Instance, error) {
	p.mu.Lock()
	p.launches = append(p.launches, request)
	instances := append([]provision.Instance(nil), p.launchOut...)
	err := p.launchErr
	p.mu.Unlock()

	select {
	case p.launchSignal <- struct{}{}:
	default:
	}
	return instances, err
}

func (p *fakeProvisioner) Start(_ context.Context, ids []string) error {
	p.mu.Lock()
	p.starts = append(p.starts, append([]string(nil), ids...))
	err := p.startErr
	p.mu.Unlock()

	select {
	case p.startSignal <- struct{}{}:
	default:
	}
	return err
}

func (p *fakeProvisioner) Hibernate(_ context.Context, ids []string) error {
	p.mu.Lock()
	p.hibernations = append(p.hibernations, append([]string(nil), ids...))
	err := p.hibernateErr
	p.mu.Unlock()
	return err
}

func (p *fakeProvisioner) Terminate(_ context.Context, ids []string) error {
	p.mu.Lock()
	p.terminated = append(p.terminated, append([]string(nil), ids...))
	p.mu.Unlock()
	return nil
}

func (p *fakeProvisioner) Renew(_ context.Context, ids []string, until time.Time) error {
	p.mu.Lock()
	p.renewals = append(p.renewals, renewCall{ids: append([]string(nil), ids...), until: until})
	err := p.renewErr
	p.mu.Unlock()
	return err
}

func (p *fakeProvisioner) List(context.Context) ([]provision.Instance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provision.Instance(nil), p.listOut...), nil
}

func (p *fakeProvisioner) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}

func waitForLaunch(t *testing.T, cloud *fakeProvisioner) provision.LaunchRequest {
	t.Helper()
	select {
	case <-cloud.launchSignal:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for launch")
	}
	cloud.mu.Lock()
	defer cloud.mu.Unlock()
	if len(cloud.launches) == 0 {
		t.Fatal("launch signal without a recorded request")
	}
	return cloud.launches[len(cloud.launches)-1]
}

func waitForCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition was not met")
}

func launchCount(cloud *fakeProvisioner) int {
	cloud.mu.Lock()
	defer cloud.mu.Unlock()
	return len(cloud.launches)
}

func ownedCount(controller *InstanceController) int {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return len(controller.owned)
}

func launchesInFlight(controller *InstanceController) int {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.launches
}

func waitForStart(t *testing.T, cloud *fakeProvisioner) {
	t.Helper()
	select {
	case <-cloud.startSignal:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for warm start")
	}
}

func TestCreateInstanceStartsHibernatedInstance(t *testing.T) {
	now := time.Unix(1_800_000_600, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceControllerWithOptions(cloud, Options{
		WarmPoolSize: 1,
		WarmMaxAge:   time.Hour,
	})
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-warm"] = &instanceRecord{
		state:        instanceStateHibernated,
		hibernatedAt: now.Add(-3 * time.Minute),
		expiresAt:    now.Add(time.Hour),
	}

	controller.CreateInstance(1)
	waitForStart(t, cloud)

	cloud.mu.Lock()
	starts := append([][]string(nil), cloud.starts...)
	launches := append([]provision.LaunchRequest(nil), cloud.launches...)
	cloud.mu.Unlock()
	if len(starts) != 1 || len(starts[0]) != 1 || starts[0][0] != "i-warm" {
		t.Fatalf("starts = %v, want [[i-warm]]", starts)
	}
	if len(launches) != 0 {
		t.Fatalf("cold launches = %v, want none", launches)
	}
	waitForCondition(t, func() bool {
		controller.mu.Lock()
		defer controller.mu.Unlock()
		return controller.owned["i-warm"].state == instanceStateRunning
	})
}

func TestCreateInstanceFallsBackToColdAfterWarmStartFailure(t *testing.T) {
	now := time.Unix(1_800_000_700, 0)
	cloud := newFakeProvisioner()
	cloud.startErr = errors.New("start failed")
	controller := NewInstanceControllerWithOptions(cloud, Options{
		WarmPoolSize: 1,
		WarmMaxAge:   time.Hour,
	})
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-warm"] = &instanceRecord{
		state:        instanceStateHibernated,
		hibernatedAt: now.Add(-3 * time.Minute),
		expiresAt:    now.Add(time.Hour),
	}

	controller.CreateInstance(1)
	waitForStart(t, cloud)
	request := waitForLaunch(t, cloud)
	if request.Count != 1 {
		t.Fatalf("fallback launch count = %d, want 1", request.Count)
	}
	controller.mu.Lock()
	state := controller.owned["i-warm"].state
	controller.mu.Unlock()
	if state != instanceStateHibernated {
		t.Fatalf("warm state after failed start = %q, want %q", state, instanceStateHibernated)
	}
}

func TestCreateInstanceKeepsWarmStartWithoutFallbackWhenRenewFails(t *testing.T) {
	now := time.Unix(1_800_000_750, 0)
	cloud := newFakeProvisioner()
	cloud.renewErr = errors.New("renew failed")
	controller := NewInstanceControllerWithOptions(cloud, Options{
		WarmPoolSize: 1,
		WarmMaxAge:   time.Hour,
	})
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-warm"] = &instanceRecord{
		state:        instanceStateHibernated,
		hibernatedAt: now.Add(-3 * time.Minute),
		expiresAt:    now.Add(time.Hour),
	}

	controller.CreateInstance(1)
	waitForStart(t, cloud)
	waitForCondition(t, func() bool {
		controller.mu.Lock()
		defer controller.mu.Unlock()
		return controller.owned["i-warm"].state == instanceStateRunning
	})
	time.Sleep(50 * time.Millisecond)
	if got := launchCount(cloud); got != 0 {
		t.Fatalf("fallback launches after a renew failure = %d, want 0", got)
	}
}

func TestCreateInstanceSkipsWarmInstanceDuringHibernationCooldown(t *testing.T) {
	now := time.Unix(1_800_000_800, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceControllerWithOptions(cloud, Options{WarmPoolSize: 1})
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-warm"] = &instanceRecord{
		state:        instanceStateHibernated,
		hibernatedAt: now.Add(-30 * time.Second),
		expiresAt:    now.Add(time.Hour),
	}

	controller.CreateInstance(1)
	request := waitForLaunch(t, cloud)
	if request.Count != 1 {
		t.Fatalf("launch count = %d, want 1", request.Count)
	}
	cloud.mu.Lock()
	starts := len(cloud.starts)
	cloud.mu.Unlock()
	if starts != 0 {
		t.Fatalf("warm starts = %d, want 0 during cooldown", starts)
	}
}

func TestHibernateInstanceTracksWarmTarget(t *testing.T) {
	now := time.Unix(1_800_000_900, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceControllerWithOptions(cloud, Options{
		WarmPoolSize: 1,
		WarmMaxAge:   time.Hour,
	})
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-1"] = &instanceRecord{state: instanceStateRunning}
	controller.owned["i-2"] = &instanceRecord{state: instanceStateRunning}

	if !controller.HibernateInstance(worker.Detail{Instance: "i-1", ID: "w-1"}) {
		t.Fatal("first hibernation was rejected")
	}
	controller.mu.Lock()
	record := controller.owned["i-1"]
	state := record.state
	hibernatedAt := record.hibernatedAt
	controller.mu.Unlock()
	if state != instanceStateHibernated || !hibernatedAt.Equal(now) {
		t.Fatalf("hibernated record = %q/%s", state, hibernatedAt)
	}
	cloud.mu.Lock()
	hibernations := append([][]string(nil), cloud.hibernations...)
	renewals := append([]renewCall(nil), cloud.renewals...)
	cloud.mu.Unlock()
	if len(hibernations) != 1 || len(hibernations[0]) != 1 || hibernations[0][0] != "i-1" {
		t.Fatalf("hibernations = %v", hibernations)
	}
	if len(renewals) != 1 || !renewals[0].until.Equal(now.Add(time.Hour)) {
		t.Fatalf("warm renewals = %v", renewals)
	}

	if controller.HibernateInstance(worker.Detail{Instance: "i-2", ID: "w-2"}) {
		t.Fatal("second hibernation exceeded the warm target")
	}
}

func TestMaintainOnceExpiresWarmInstance(t *testing.T) {
	now := time.Unix(1_800_001_000, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceControllerWithOptions(cloud, Options{
		WarmPoolSize: 1,
		WarmMaxAge:   time.Hour,
	})
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-warm"] = &instanceRecord{
		state:        instanceStateHibernated,
		hibernatedAt: now.Add(-2 * time.Hour),
		expiresAt:    now.Add(-time.Hour),
	}
	cloud.listOut = []provision.Instance{{
		ID:        "i-warm",
		State:     "stopped",
		CreatedAt: now.Add(-2 * time.Hour),
		ExpiresAt: now.Add(-time.Hour),
	}}

	controller.maintainOnce(now)
	waitForCondition(t, func() bool {
		controller.mu.Lock()
		defer controller.mu.Unlock()
		_, exists := controller.owned["i-warm"]
		return !exists
	})
	cloud.mu.Lock()
	terminated := append([][]string(nil), cloud.terminated...)
	cloud.mu.Unlock()
	if len(terminated) != 1 || len(terminated[0]) != 1 || terminated[0][0] != "i-warm" {
		t.Fatalf("terminations = %v, want [[i-warm]]", terminated)
	}
}

func TestMaintainOnceTerminatesExcessWarmInstances(t *testing.T) {
	now := time.Unix(1_800_001_050, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceControllerWithOptions(cloud, Options{
		WarmPoolSize: 1,
		WarmMaxAge:   24 * time.Hour,
	})
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-old"] = &instanceRecord{
		state:        instanceStateHibernated,
		hibernatedAt: now.Add(-2 * time.Hour),
	}
	controller.owned["i-new"] = &instanceRecord{
		state:        instanceStateHibernated,
		hibernatedAt: now.Add(-time.Hour),
	}
	cloud.listOut = []provision.Instance{
		{ID: "i-old", State: "stopped"},
		{ID: "i-new", State: "stopped"},
	}

	controller.maintainOnce(now)
	waitForCondition(t, func() bool {
		controller.mu.Lock()
		defer controller.mu.Unlock()
		_, exists := controller.owned["i-old"]
		return !exists
	})
	if _, exists := controller.owned["i-new"]; !exists {
		t.Fatal("newest warm instance was terminated")
	}
	cloud.mu.Lock()
	terminated := append([][]string(nil), cloud.terminated...)
	cloud.mu.Unlock()
	if len(terminated) != 1 || len(terminated[0]) != 1 || terminated[0][0] != "i-old" {
		t.Fatalf("terminations = %v, want [[i-old]]", terminated)
	}
}

func TestCreateInstanceLaunchesShortfall(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cloud := newFakeProvisioner()
	cloud.launchOut = []provision.Instance{
		{ID: "i-1", CreatedAt: now, ExpiresAt: now.Add(instanceBootstrapTTL)},
		{ID: "i-2", CreatedAt: now, ExpiresAt: now.Add(instanceBootstrapTTL)},
	}
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	defer controller.Stop()

	controller.CreateInstance(2)
	request := waitForLaunch(t, cloud)
	if request.Count != 2 {
		t.Fatalf("launch count = %d, want 2", request.Count)
	}
	if !request.CreatedAt.Equal(now) {
		t.Fatalf("created at = %s, want %s", request.CreatedAt, now)
	}
	if want := now.Add(instanceBootstrapTTL); !request.Deadline.Equal(want) {
		t.Fatalf("deadline = %s, want %s", request.Deadline, want)
	}
	if !strings.HasPrefix(request.ClientToken, "launch-") {
		t.Fatalf("client token = %q", request.ClientToken)
	}
	waitForCondition(t, func() bool { return ownedCount(controller) == 2 })
	waitForCondition(t, func() bool { return launchesInFlight(controller) == 0 })

	controller.CreateInstance(2)
	if got := launchCount(cloud); got != 1 {
		t.Fatalf("launches within cooldown = %d, want 1", got)
	}

	now = now.Add(instanceLaunchCooldown)
	cloud.mu.Lock()
	cloud.launchOut = []provision.Instance{{ID: "i-3"}}
	cloud.mu.Unlock()

	controller.CreateInstance(3)
	request = waitForLaunch(t, cloud)
	if request.Count != 1 {
		t.Fatalf("second launch count = %d, want 1", request.Count)
	}
	waitForCondition(t, func() bool { return ownedCount(controller) == 3 })
}

func TestCreateInstanceCapsAtMaxWorkers(t *testing.T) {
	now := time.Unix(1_800_000_100, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	defer controller.Stop()

	controller.CreateInstance(maxWorkers + 5)
	request := waitForLaunch(t, cloud)
	if request.Count != maxWorkers {
		t.Fatalf("launch count = %d, want %d", request.Count, maxWorkers)
	}
}

func TestCreateInstanceRetriesAfterFailureAndCooldown(t *testing.T) {
	now := time.Unix(1_800_000_200, 0)
	cloud := newFakeProvisioner()
	cloud.launchErr = errors.New("launch failed")
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	defer controller.Stop()

	controller.CreateInstance(1)
	waitForLaunch(t, cloud)
	waitForCondition(t, func() bool { return launchesInFlight(controller) == 0 })

	controller.CreateInstance(1)
	if got := launchCount(cloud); got != 1 {
		t.Fatalf("launches within cooldown = %d, want 1", got)
	}

	now = now.Add(instanceLaunchCooldown)
	controller.CreateInstance(1)
	waitForLaunch(t, cloud)
	if got := launchCount(cloud); got != 2 {
		t.Fatalf("launch attempts = %d, want 2", got)
	}
}

func TestRemoveInstanceTerminatesOnlyOwned(t *testing.T) {
	now := time.Unix(1_800_000_300, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	defer controller.Stop()
	controller.owned["i-1"] = &instanceRecord{
		createdAt: now,
		renewedAt: now,
		expiresAt: now.Add(time.Minute),
	}

	controller.RemoveInstance(worker.Detail{Instance: "i-1", ID: "w-1"})
	controller.RemoveInstance(worker.Detail{Instance: "manual", ID: "w-2"})

	cloud.mu.Lock()
	terminated := append([][]string(nil), cloud.terminated...)
	cloud.mu.Unlock()
	if len(terminated) != 1 || len(terminated[0]) != 1 || terminated[0][0] != "i-1" {
		t.Fatalf("terminations = %v, want [[i-1]]", terminated)
	}
	if _, ok := controller.owned["i-1"]; ok {
		t.Fatal("terminated instance remains owned")
	}
}

func TestListAdoptsAndRenewOwned(t *testing.T) {
	now := time.Unix(1_800_000_400, 0)
	cloud := newFakeProvisioner()
	cloud.listOut = []provision.Instance{{
		ID:        "i-1",
		CreatedAt: now,
		ExpiresAt: now.Add(time.Minute),
	}}
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	defer controller.Stop()

	controller.list(now)
	controller.mu.Lock()
	record := controller.owned["i-1"]
	controller.mu.Unlock()
	if record == nil {
		t.Fatal("listed instance was not adopted")
	}

	controller.renewOwned(now)
	cloud.mu.Lock()
	renewals := append([]renewCall(nil), cloud.renewals...)
	cloud.mu.Unlock()
	if len(renewals) != 1 {
		t.Fatalf("renewals = %v, want one", renewals)
	}
	if want := now.Add(instanceLiveTTL); !renewals[0].until.Equal(want) {
		t.Fatalf("renew deadline = %s, want %s", renewals[0].until, want)
	}
	if len(renewals[0].ids) != 1 || renewals[0].ids[0] != "i-1" {
		t.Fatalf("renew ids = %v, want [i-1]", renewals[0].ids)
	}

	controller.renewOwned(now)
	cloud.mu.Lock()
	count := len(cloud.renewals)
	cloud.mu.Unlock()
	if count != 1 {
		t.Fatalf("renewals after duplicate call = %d, want 1", count)
	}
}

func TestListPrunesMissingInstancesAfterGrace(t *testing.T) {
	now := time.Unix(1_800_000_500, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	defer controller.Stop()

	controller.owned["i-gone"] = &instanceRecord{
		createdAt: now.Add(-instanceDiscoveryGrace),
		state:     instanceStateRunning,
	}
	controller.owned["i-new"] = &instanceRecord{
		createdAt: now,
		state:     instanceStateRunning,
	}
	controller.owned["i-terminating"] = &instanceRecord{
		createdAt: now.Add(-instanceDiscoveryGrace),
		state:     instanceStateRunning,
	}
	controller.terminating["i-terminating"] = now

	controller.list(now)

	controller.mu.Lock()
	defer controller.mu.Unlock()
	if _, ok := controller.owned["i-gone"]; ok {
		t.Fatal("missing instance past grace period was not pruned")
	}
	if _, ok := controller.owned["i-new"]; !ok {
		t.Fatal("newly launched instance within grace period was pruned")
	}
	if _, ok := controller.owned["i-terminating"]; !ok {
		t.Fatal("terminating instance was pruned")
	}
}

func TestShutdownPreservesWarmInstances(t *testing.T) {
	now := time.Unix(1_800_000_550, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	controller.owned["i-warm"] = &instanceRecord{
		state:     instanceStateHibernated,
		expiresAt: now.Add(24 * time.Hour),
	}
	controller.owned["i-run"] = &instanceRecord{
		createdAt: now,
		renewedAt: now,
		expiresAt: now.Add(time.Minute),
		state:     instanceStateRunning,
	}

	controller.Shutdown(context.Background())

	cloud.mu.Lock()
	renewals := append([]renewCall(nil), cloud.renewals...)
	cloud.mu.Unlock()
	if len(renewals) != 1 {
		t.Fatalf("renewals = %v, want one for the running instance", renewals)
	}
	if len(renewals[0].ids) != 1 || renewals[0].ids[0] != "i-run" {
		t.Fatalf("renew ids = %v, want [i-run]", renewals[0].ids)
	}
	if want := now.Add(instanceShutdownTTL); !renewals[0].until.Equal(want) {
		t.Fatalf("shutdown deadline = %s, want %s", renewals[0].until, want)
	}
}

func TestShutdownRenewsAndCloses(t *testing.T) {
	now := time.Unix(1_800_000_500, 0)
	cloud := newFakeProvisioner()
	controller := NewInstanceController(cloud)
	controller.now = func() time.Time { return now }
	controller.owned["i-1"] = &instanceRecord{
		createdAt: now,
		renewedAt: now,
		expiresAt: now.Add(time.Minute),
	}

	controller.Shutdown(context.Background())

	cloud.mu.Lock()
	renewals := append([]renewCall(nil), cloud.renewals...)
	closed := cloud.closed
	cloud.mu.Unlock()
	if len(renewals) != 1 {
		t.Fatalf("renewals = %v, want one", renewals)
	}
	if want := now.Add(instanceShutdownTTL); !renewals[0].until.Equal(want) {
		t.Fatalf("shutdown deadline = %s, want %s", renewals[0].until, want)
	}
	if !closed {
		t.Fatal("provisioner was not closed")
	}
	controller.mu.Lock()
	stopped := controller.stopped
	controller.mu.Unlock()
	if !stopped {
		t.Fatal("controller was not stopped")
	}
}
