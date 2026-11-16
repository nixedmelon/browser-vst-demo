package instance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"sync"
	"time"
	"vst-browser-demo/internal/gateway/worker"
	"vst-browser-demo/internal/provision"
)

const (
	instanceReconcileInterval = 5 * time.Second
	instanceLaunchCooldown    = 10 * time.Second
	instanceListInterval      = 30 * time.Second
	instanceRenewInterval     = 60 * time.Second
	instanceBootstrapTTL      = 15 * time.Minute
	instanceLiveTTL           = 10 * time.Minute
	instanceShutdownTTL       = 2 * time.Minute
	instanceAPITimeout        = 30 * time.Second
	maxWorkers                = 10
)

type instanceRecord struct {
	createdAt time.Time
	renewedAt time.Time
	expiresAt time.Time
}

type InstanceController struct {
	provisioner provision.Provisioner
	now         func() time.Time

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
	ctx, cancel := context.WithCancel(context.Background())
	return &InstanceController{
		provisioner: provisioner,
		now:         time.Now,
		owned:       make(map[string]*instanceRecord),
		terminating: make(map[string]time.Time),
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
		ctx:         ctx,
		cancel:      cancel,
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
	if now.Sub(c.lastLaunch) < instanceLaunchCooldown {
		c.mu.Unlock()
		return
	}
	shortfall := count - len(c.owned) - c.launches
	available := maxWorkers - len(c.owned) - c.launches
	if shortfall > available {
		shortfall = available
	}
	if shortfall <= 0 {
		c.mu.Unlock()
		return
	}
	c.lastLaunch = now
	c.launches += shortfall
	c.mu.Unlock()

	go c.launchOne(now, shortfall)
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
}

func (c *InstanceController) renewOwned(now time.Time) {
	deadline := now.Add(instanceLiveTTL)

	c.mu.Lock()
	ids := make([]string, 0, len(c.owned))
	for id, record := range c.owned {
		if _, terminating := c.terminating[id]; terminating {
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
	for id := range c.owned {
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
	for _, instance := range instances {
		if instance.ID == "" {
			continue
		}
		if _, ok := c.owned[instance.ID]; ok {
			continue
		}
		createdAt := instance.CreatedAt
		if createdAt.IsZero() {
			createdAt = now
		}
		c.owned[instance.ID] = &instanceRecord{
			createdAt: createdAt,
			renewedAt: now,
			expiresAt: instance.ExpiresAt,
		}
	}
}

func newLaunchToken() string {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("launch-%d", time.Now().UnixNano())
	}
	return "launch-" + hex.EncodeToString(buffer)
}
