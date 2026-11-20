// Package provision defines the gateway-owned instance provisioning contract.
// Workers report to the gateway; the gateway decides when instances exist.
package provision

import (
	"context"
	"time"
)

const (
	TagManaged       = "vst:managed"
	TagOwner         = "vst:owner"
	TagCreatedAt     = "vst:created-at"
	TagExpiresAt     = "vst:expires-at"
	TagLaunchRequest = "vst:launch-request"
)

// Instance is a provisioned compute instance, independent of whether a worker
// agent has registered on it yet.
type Instance struct {
	ID        string
	State     string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// LaunchRequest asks the provisioner for Count additional workers. ClientToken
// makes retries idempotent. Deadline is the initial deletion deadline tagged on
// every launched instance.
type LaunchRequest struct {
	Count       int
	ClientToken string
	CreatedAt   time.Time
	Deadline    time.Time
}

// Provisioner is implemented by the cloud integration. The gateway controller
// owns the calls; workers never call it.
type Provisioner interface {
	Launch(ctx context.Context, request LaunchRequest) ([]Instance, error)
	Start(ctx context.Context, instanceIDs []string) error
	Hibernate(ctx context.Context, instanceIDs []string) error
	Terminate(ctx context.Context, instanceIDs []string) error
	Renew(ctx context.Context, instanceIDs []string, until time.Time) error
	List(ctx context.Context) ([]Instance, error)
	Close() error
}

// Tags returns the standard lifecycle tags placed on a new instance.
func Tags(owner, requestID string, createdAt, deadline time.Time) map[string]string {
	tags := map[string]string{
		TagManaged:   "true",
		TagOwner:     owner,
		TagCreatedAt: createdAt.UTC().Format(time.RFC3339),
		TagExpiresAt: deadline.UTC().Format(time.RFC3339),
	}
	if requestID != "" {
		tags[TagLaunchRequest] = requestID
	}
	return tags
}

// Expiry reads the deletion deadline from an instance tag set.
func Expiry(tags map[string]string) (time.Time, bool) {
	value := tags[TagExpiresAt]
	if value == "" {
		return time.Time{}, false
	}
	expiry, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, false
	}
	return expiry, true
}
