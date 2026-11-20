// Command deadline-sweeper is the AWS-side fail-safe for worker instances. It
// runs on a schedule outside the gateway and terminates instances whose
// vst:expires-at tag has passed. If the gateway dies, its instances stop being
// renewed and this function reaps them.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"

	"vst-browser-demo/internal/provision"
)

const (
	defaultGrace   = 60 * time.Second
	maxTerminateAt = 1000
)

type ec2Client interface {
	DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	CancelSpotInstanceRequests(context.Context, *ec2.CancelSpotInstanceRequestsInput, ...func(*ec2.Options)) (*ec2.CancelSpotInstanceRequestsOutput, error)
	TerminateInstances(context.Context, *ec2.TerminateInstancesInput, ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error)
}

func main() {
	lambda.Start(handle)
}

func handle(ctx context.Context, _ json.RawMessage) error {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return fmt.Errorf("load AWS config: %w", err)
	}
	terminated, err := sweep(ctx, ec2.NewFromConfig(cfg), time.Now(), graceFromEnv())
	if err != nil {
		return err
	}
	log.Printf("deadline sweeper terminated %d instance(s): %v", len(terminated), terminated)
	return nil
}

func graceFromEnv() time.Duration {
	value := os.Getenv("GRACE_SECONDS")
	if value == "" {
		return defaultGrace
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds < 0 {
		return defaultGrace
	}
	return time.Duration(seconds) * time.Second
}

// cancelSpotRequestBatch cancels a batch and retries individually when EC2
// rejects the batch for an already-closed request, so one stale ID cannot
// prevent the remaining persistent requests from being cancelled.
func cancelSpotRequestBatch(ctx context.Context, client ec2Client, requestIDs []string) error {
	_, err := client.CancelSpotInstanceRequests(ctx, &ec2.CancelSpotInstanceRequestsInput{
		SpotInstanceRequestIds: append([]string(nil), requestIDs...),
	})
	if err == nil {
		return nil
	}
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "InvalidSpotInstanceRequestID.NotFound" {
		return err
	}
	if len(requestIDs) == 1 {
		return nil
	}
	for _, requestID := range requestIDs {
		if err := cancelSpotRequestBatch(ctx, client, []string{requestID}); err != nil {
			return err
		}
	}
	return nil
}

func sweep(ctx context.Context, client ec2Client, now time.Time, grace time.Duration) ([]string, error) {
	filters := []types.Filter{
		{Name: aws.String("tag:" + provision.TagManaged), Values: []string{"true"}},
		{Name: aws.String("instance-state-name"), Values: []string{"pending", "running", "stopping", "stopped"}},
	}
	var expired []string
	var spotRequests []string
	seenRequests := make(map[string]bool)
	var nextToken *string
	for {
		output, err := client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
			Filters:   filters,
			NextToken: nextToken,
		})
		if err != nil {
			return nil, fmt.Errorf("describe instances: %w", err)
		}
		for _, reservation := range output.Reservations {
			for _, instance := range reservation.Instances {
				id := aws.ToString(instance.InstanceId)
				if id == "" {
					continue
				}
				tags := make(map[string]string, len(instance.Tags))
				for _, tag := range instance.Tags {
					tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
				}
				expiresAt, ok := provision.Expiry(tags)
				if !ok {
					log.Printf("deadline sweeper: instance %s has no valid %s tag; skipping", id, provision.TagExpiresAt)
					continue
				}
				if now.After(expiresAt.Add(grace)) {
					expired = append(expired, id)
					if requestID := aws.ToString(instance.SpotInstanceRequestId); requestID != "" && !seenRequests[requestID] {
						seenRequests[requestID] = true
						spotRequests = append(spotRequests, requestID)
					}
				}
			}
		}
		if aws.ToString(output.NextToken) == "" {
			break
		}
		nextToken = output.NextToken
	}
	for start := 0; start < len(spotRequests); start += maxTerminateAt {
		end := min(start+maxTerminateAt, len(spotRequests))
		if err := cancelSpotRequestBatch(ctx, client, spotRequests[start:end]); err != nil {
			return expired, fmt.Errorf("cancel spot instance requests: %w", err)
		}
	}
	for start := 0; start < len(expired); start += maxTerminateAt {
		end := min(start+maxTerminateAt, len(expired))
		if _, err := client.TerminateInstances(ctx, &ec2.TerminateInstancesInput{
			InstanceIds: append([]string(nil), expired[start:end]...),
		}); err != nil {
			return expired, fmt.Errorf("terminate instances: %w", err)
		}
	}
	return expired, nil
}
