package instance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"
	"vst-browser-demo/internal/gateway/worker"
	"vst-browser-demo/internal/provision"
)

const (
	instanceReconcileInterval      = 5 * time.Second
	instanceLaunchCooldown         = 10 * time.Second
	instanceListInterval           = 30 * time.Second
	instanceDiscoveryGrace         = 2 * time.Minute
	instanceRenewInterval          = 60 * time.Second
	instanceBootstrapTTL           = 15 * time.Minute
	instanceLiveTTL                = 10 * time.Minute
	instanceShutdownTTL            = 2 * time.Minute
	instanceAPITimeout             = 30 * time.Second
	instanceHibernateStartCooldown = 2 * time.Minute
	maxWorkers                     = 10
	defaultWarmMaxAge              = 7 * 24 * time.Hour
)

const (
	instanceStateRunning     = "running"
	instanceStateStarting    = "starting"
	instanceStateHibernating = "hibernating"
	instanceStateHibernated  = "hibernated"
)

type Options struct {
	WarmPoolSize int
	WarmMaxAge   time.Duration
}

type instanceRecord struct {
	createdAt    time.Time
	renewedAt    time.Time
	expiresAt    time.Time
	state        string
	startedAt    time.Time
	hibernatedAt time.Time
}

type InstanceController struct {
	provisioner  provision.Provisioner
	now          func() time.Time
	warmPoolSize int
	warmMaxAge   time.Duration

	mu          sync.Mutex
	owned       map[string]*instanceRecord
	terminating map[string]time.Time
	lastLaunch  time.Time
	lastList    time.Time
	lastRenew   time.Time
	launches    int
	started     bool
	stopped     bool
	stop        chan struct{}
	done        chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
}

func NewInstanceController(provisioner provision.Provisioner) *InstanceController {
	return NewInstanceControllerWithOptions(provisioner, Options{})
}

func NewInstanceControllerWithOptions(provisioner provision.Provisioner, options Options) *InstanceController {
	warmMaxAge := options.WarmMaxAge
	if warmMaxAge <= 0 {
		warmMaxAge = defaultWarmMaxAge
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &InstanceController{
		provisioner:  provisioner,
		now:          time.Now,
		warmPoolSize: options.WarmPoolSize,
		warmMaxAge:   warmMaxAge,
		owned:        make(map[string]*instanceRecord),
		terminating:  make(map[string]time.Time),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
		ctx:          ctx,
		cancel:       cancel,
	}
}

func (c *InstanceController) CreateInstance(count int) {
	if c.provisioner == nil || count <= 0 {
		return
	}

	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	now := c.now()
	running := c.runningCountLocked()
	need := count - running
	if need <= 0 {
		c.mu.Unlock()
		return
	}

	warmIDs := make([]string, 0, need)
	if c.warmPoolSize > 0 {
		for id, record := range c.owned {
			if len(warmIDs) >= need || len(warmIDs) >= c.warmPoolSize {
				break
			}
			if _, terminating := c.terminating[id]; terminating {
				continue
			}
			if record.state != instanceStateHibernated {
				continue
			}
			if !record.hibernatedAt.IsZero() &&
				now.Sub(record.hibernatedAt) < instanceHibernateStartCooldown {
				continue
			}
			record.state = instanceStateStarting
			record.startedAt = now
			warmIDs = append(warmIDs, id)
		}
	}

	cold := need - len(warmIDs)
	if cold > 0 {
		available := maxWorkers - running - len(warmIDs)
		if cold > available {
			cold = available
		}
		if now.Sub(c.lastLaunch) < instanceLaunchCooldown {
			cold = 0
		}
		if cold > 0 {
			c.lastLaunch = now
			c.launches += cold
		}
	}
	c.mu.Unlock()

	for _, id := range warmIDs {
		go c.startWarm(id, now)
	}
	if cold > 0 {
		go c.launchOne(now, cold)
	}
}

func (c *InstanceController) startWarm(id string, now time.Time) {
	ctx, cancel := context.WithTimeout(c.ctx, instanceAPITimeout)
	defer cancel()

	if err := c.provisioner.Start(ctx, []string{id}); err != nil {
		c.mu.Lock()
		if record := c.owned[id]; record != nil && record.state == instanceStateStarting {
			record.state = instanceStateHibernated
			record.startedAt = time.Time{}
		}
		c.mu.Unlock()
		log.Printf("warm instance %s start failed: %v", id, err)
		c.fallbackLaunch(now)
		return
	}

	renewErr := c.provisioner.Renew(ctx, []string{id}, now.Add(instanceLiveTTL))
	c.mu.Lock()
	if record := c.owned[id]; record != nil {
		record.state = instanceStateRunning
		record.startedAt = time.Time{}
		record.expiresAt = now.Add(instanceLiveTTL)
	}
	c.mu.Unlock()
	if renewErr != nil {
		log.Printf("warm instance %s deadline renewal failed: %v", id, renewErr)
	}
}

func (c *InstanceController) fallbackLaunch(now time.Time) {
	c.mu.Lock()
	if c.stopped || now.Sub(c.lastLaunch) < instanceLaunchCooldown ||
		c.runningCountLocked() >= maxWorkers {
		c.mu.Unlock()
		return
	}
	c.lastLaunch = now
	c.launches++
	c.mu.Unlock()

	go c.launchOne(now, 1)
}

func (c *InstanceController) runningCountLocked() int {
	count := c.launches
	for _, record := range c.owned {
		switch record.state {
		case "", instanceStateRunning, instanceStateStarting:
			count++
		}
	}
	return count
}

func (c *InstanceController) warmCountLocked() int {
	count := 0
	for id, record := range c.owned {
		if _, terminating := c.terminating[id]; terminating {
			continue
		}
		if record.state == instanceStateHibernated || record.state == instanceStateHibernating {
			count++
		}
	}
	return count
}

func stateFromInstance(state string) string {
	switch state {
	case "stopped":
		return instanceStateHibernated
	case "stopping":
		return instanceStateHibernating
	default:
		return instanceStateRunning
	}
}

func (c *InstanceController) launchOne(now time.Time, count int) {
	defer func() {
		c.mu.Lock()
		c.launches -= count
		c.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(c.ctx, instanceAPITimeout)
	defer cancel()

	deadline := now.Add(instanceBootstrapTTL)
	instances, err := c.provisioner.Launch(ctx, provision.LaunchRequest{
		Count:       count,
		ClientToken: newLaunchToken(),
		CreatedAt:   now,
		Deadline:    deadline,
	})
	if err != nil {
		log.Printf("instance launch failed: %v", err)
		return
	}

	c.mu.Lock()
	for _, instance := range instances {
		if instance.ID == "" {
			continue
		}
		createdAt := instance.CreatedAt
		if createdAt.IsZero() {
			createdAt = now
		}
		expiresAt := instance.ExpiresAt
		if expiresAt.IsZero() {
			expiresAt = deadline
		}
		c.owned[instance.ID] = &instanceRecord{
			createdAt: createdAt,
			renewedAt: now,
			expiresAt: expiresAt,
			state:     stateFromInstance(instance.State),
		}
	}
	c.mu.Unlock()
	log.Printf("instance provisioner launched %d instance(s)", len(instances))
}

func (c *InstanceController) RemoveInstance(info worker.Detail) {
	if info.Instance == "" || c.provisioner == nil {
		return
	}
	c.terminate([]string{info.Instance}, "worker removed")
}

func (c *InstanceController) HibernateInstance(info worker.Detail) bool {
	if info.Instance == "" || c.provisioner == nil || c.warmPoolSize <= 0 {
		return false
	}

	c.mu.Lock()
	record := c.owned[info.Instance]
	if _, terminating := c.terminating[info.Instance]; terminating ||
		record == nil || record.state == instanceStateHibernated ||
		record.state == instanceStateHibernating {
		c.mu.Unlock()
		return false
	}
	if c.warmCountLocked() >= c.warmPoolSize {
		c.mu.Unlock()
		return false
	}
	record.state = instanceStateHibernating
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), instanceAPITimeout)
	defer cancel()
	if err := c.provisioner.Hibernate(ctx, []string{info.Instance}); err != nil {
		c.mu.Lock()
		if record.state == instanceStateHibernating {
			record.state = instanceStateRunning
		}
		c.mu.Unlock()
		log.Printf("instance hibernation failed for %s: %v", info.Instance, err)
		return false
	}

	now := c.now()
	expiresAt := now.Add(c.warmMaxAge)
	c.mu.Lock()
	record.state = instanceStateHibernated
	record.hibernatedAt = now
	record.startedAt = time.Time{}
	record.expiresAt = expiresAt
	c.mu.Unlock()

	renewCtx, renewCancel := context.WithTimeout(context.Background(), instanceAPITimeout)
	defer renewCancel()
	if err := c.provisioner.Renew(renewCtx, []string{info.Instance}, expiresAt); err != nil {
		log.Printf("warm instance %s expiry update failed: %v", info.Instance, err)
	}
	log.Printf("instance %s stopped for warm pool", info.Instance)
	return true
}

func (c *InstanceController) Start() {
	if c.provisioner == nil {
		return
	}
	c.mu.Lock()
	if c.started || c.stopped {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go c.maintain()
}

func (c *InstanceController) maintain() {
	defer close(c.done)
	ticker := time.NewTicker(instanceReconcileInterval)
	defer ticker.Stop()

	c.list(c.now())
	for {
		select {
		case <-ticker.C:
			c.maintainOnce(c.now())
		case <-c.stop:
			return
		}
	}
}

func (c *InstanceController) maintainOnce(now time.Time) {
	c.mu.Lock()
	renewDue := now.Sub(c.lastRenew) >= instanceRenewInterval
	listDue := now.Sub(c.lastList) >= instanceListInterval
	if renewDue {
		c.lastRenew = now
	}
	c.mu.Unlock()

	if renewDue {
		c.renewOwned(now)
	}
	if listDue {
		c.list(now)
	}

	type warmEntry struct {
		id           string
		hibernatedAt time.Time
	}

	c.mu.Lock()
	expired := make([]string, 0)
	warm := make([]warmEntry, 0)
	for id, record := range c.owned {
		if _, terminating := c.terminating[id]; terminating {
			continue
		}
		if record.state != instanceStateHibernated {
			continue
		}
		if record.hibernatedAt.IsZero() {
			record.hibernatedAt = now
			continue
		}
		if c.warmPoolSize <= 0 || now.Sub(record.hibernatedAt) >= c.warmMaxAge {
			expired = append(expired, id)
			continue
		}
		warm = append(warm, warmEntry{id: id, hibernatedAt: record.hibernatedAt})
	}
	if c.warmPoolSize > 0 && len(warm) > c.warmPoolSize {
		sort.Slice(warm, func(left, right int) bool {
			return warm[left].hibernatedAt.Before(warm[right].hibernatedAt)
		})
		for _, entry := range warm[:len(warm)-c.warmPoolSize] {
			expired = append(expired, entry.id)
		}
	}
	c.mu.Unlock()
	if len(expired) > 0 {
		c.terminate(expired, "warm pool expired")
	}
}

func (c *InstanceController) renewOwned(now time.Time) {
	deadline := now.Add(instanceLiveTTL)

	c.mu.Lock()
	ids := make([]string, 0, len(c.owned))
	for id, record := range c.owned {
		if _, terminating := c.terminating[id]; terminating {
			continue
		}
		if record.state == instanceStateHibernated || record.state == instanceStateHibernating {
			continue
		}
		if deadline.After(record.expiresAt) {
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	if len(ids) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(c.ctx, instanceAPITimeout)
	defer cancel()
	if err := c.provisioner.Renew(ctx, ids, deadline); err != nil {
		log.Printf("instance deadline renew failed for %d instance(s): %v", len(ids), err)
		return
	}

	c.mu.Lock()
	for _, id := range ids {
		if record := c.owned[id]; record != nil {
			record.renewedAt = now
			record.expiresAt = deadline
		}
	}
	c.mu.Unlock()
}

func (c *InstanceController) Stop() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	c.cancel()
	close(c.stop)
	started := c.started
	c.mu.Unlock()
	if started {
		<-c.done
	}
}

func (c *InstanceController) Shutdown(ctx context.Context) {
	c.Stop()
	if c.provisioner == nil {
		return
	}

	c.mu.Lock()
	ids := make([]string, 0, len(c.owned))
	for id, record := range c.owned {
		if record.state == instanceStateHibernated || record.state == instanceStateHibernating {
			continue
		}
		ids = append(ids, id)
	}
	c.mu.Unlock()

	if len(ids) > 0 {
		deadline := c.now().Add(instanceShutdownTTL)
		if err := c.provisioner.Renew(ctx, ids, deadline); err != nil {
			log.Printf("instance shutdown deadline renew failed: %v", err)
		}
	}
	_ = c.provisioner.Close()
}

func (c *InstanceController) terminate(ids []string, reason string) {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))

	c.mu.Lock()
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if _, ok := c.owned[id]; !ok {
			continue
		}
		if _, ok := c.terminating[id]; ok {
			continue
		}
		c.terminating[id] = c.now()
		unique = append(unique, id)
	}
	c.mu.Unlock()
	if len(unique) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), instanceAPITimeout)
	defer cancel()
	err := c.provisioner.Terminate(ctx, unique)

	c.mu.Lock()
	for _, id := range unique {
		delete(c.terminating, id)
		if err == nil {
			delete(c.owned, id)
		}
	}
	c.mu.Unlock()

	if err != nil {
		log.Printf("instance termination failed for %d instance(s): %v", len(unique), err)
		return
	}
	log.Printf("terminated %d instance(s): %s", len(unique), reason)
}

func (c *InstanceController) list(now time.Time) {
	ctx, cancel := context.WithTimeout(c.ctx, instanceAPITimeout)
	defer cancel()
	instances, err := c.provisioner.List(ctx)
	if err != nil {
		log.Printf("instance list failed: %v", err)
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	c.lastList = now
	seen := make(map[string]struct{}, len(instances))
	for _, instance := range instances {
		if instance.ID == "" {
			continue
		}
		seen[instance.ID] = struct{}{}
		state := stateFromInstance(instance.State)
		if record := c.owned[instance.ID]; record != nil {
			if record.state != instanceStateStarting {
				record.state = state
			}
			if state == instanceStateHibernated && record.hibernatedAt.IsZero() {
				record.hibernatedAt = now
			}
			if !instance.ExpiresAt.IsZero() {
				record.expiresAt = instance.ExpiresAt
			}
			continue
		}
		createdAt := instance.CreatedAt
		if createdAt.IsZero() {
			createdAt = now
		}
		record := &instanceRecord{
			createdAt: createdAt,
			renewedAt: now,
			expiresAt: instance.ExpiresAt,
			state:     state,
		}
		if state == instanceStateHibernated {
			record.hibernatedAt = now
		}
		c.owned[instance.ID] = record
	}

	// Instances can disappear without the gateway terminating them: a failed
	// boot never registers, a Spot request is reclaimed, or the deadline
	// sweeper stops an expired instance. Keep a short grace period for
	// RunInstances eventual consistency, then drop the stale record so it stops
	// counting as capacity and the controller can replace it.
	pruned := 0
	for id, record := range c.owned {
		if _, ok := seen[id]; ok {
			continue
		}
		if _, terminating := c.terminating[id]; terminating {
			continue
		}
		if now.Sub(record.createdAt) < instanceDiscoveryGrace {
			continue
		}
		delete(c.owned, id)
		pruned++
	}
	if pruned > 0 {
		log.Printf("instance list pruned %d missing instance(s)", pruned)
	}
}

func newLaunchToken() string {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("launch-%d", time.Now().UnixNano())
	}
	return "launch-" + hex.EncodeToString(buffer)
}
