package main

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"vst-browser-demo/internal/provision"
)

type fakeSweeperClient struct {
	pages      []*ec2.DescribeInstancesOutput
	cancelled  []*ec2.CancelSpotInstanceRequestsInput
	terminated []*ec2.TerminateInstancesInput
}

func (f *fakeSweeperClient) DescribeInstances(_ context.Context, _ *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	page := f.pages[0]
	f.pages = f.pages[1:]
	return page, nil
}

func (f *fakeSweeperClient) CancelSpotInstanceRequests(_ context.Context, input *ec2.CancelSpotInstanceRequestsInput, _ ...func(*ec2.Options)) (*ec2.CancelSpotInstanceRequestsOutput, error) {
	f.cancelled = append(f.cancelled, input)
	return &ec2.CancelSpotInstanceRequestsOutput{}, nil
}

func (f *fakeSweeperClient) TerminateInstances(_ context.Context, input *ec2.TerminateInstancesInput, _ ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error) {
	f.terminated = append(f.terminated, input)
	return &ec2.TerminateInstancesOutput{}, nil
}

func TestSweepTerminatesExpiredInstancesOnly(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	client := &fakeSweeperClient{pages: []*ec2.DescribeInstancesOutput{{
		Reservations: []types.Reservation{{Instances: []types.Instance{
			{
				InstanceId:            aws.String("i-expired"),
				SpotInstanceRequestId: aws.String("sir-expired"),
				Tags: []types.Tag{{
					Key:   aws.String(provision.TagExpiresAt),
					Value: aws.String(now.Add(-2 * time.Minute).UTC().Format(time.RFC3339)),
				}},
			},
			{
				InstanceId:            aws.String("i-fresh"),
				SpotInstanceRequestId: aws.String("sir-fresh"),
				Tags: []types.Tag{{
					Key:   aws.String(provision.TagExpiresAt),
					Value: aws.String(now.Add(time.Minute).UTC().Format(time.RFC3339)),
				}},
			},
			{
				InstanceId: aws.String("i-grace"),
				Tags: []types.Tag{{
					Key:   aws.String(provision.TagExpiresAt),
					Value: aws.String(now.Add(-30 * time.Second).UTC().Format(time.RFC3339)),
				}},
			},
			{
				InstanceId: aws.String("i-missing"),
			},
			{
				InstanceId: aws.String("i-invalid"),
				Tags: []types.Tag{{
					Key:   aws.String(provision.TagExpiresAt),
					Value: aws.String("not-a-time"),
				}},
			},
		}}},
	}}}

	terminated, err := sweep(context.Background(), client, now, time.Minute)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(terminated) != 1 || terminated[0] != "i-expired" {
		t.Fatalf("terminated = %v, want [i-expired]", terminated)
	}
	if len(client.terminated) != 1 || len(client.terminated[0].InstanceIds) != 1 ||
		client.terminated[0].InstanceIds[0] != "i-expired" {
		t.Fatalf("terminate calls = %+v", client.terminated)
	}
	if len(client.cancelled) != 1 || len(client.cancelled[0].SpotInstanceRequestIds) != 1 ||
		client.cancelled[0].SpotInstanceRequestIds[0] != "sir-expired" {
		t.Fatalf("cancel calls = %+v", client.cancelled)
	}
}

func TestSweepPaginates(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	expired := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	tags := []types.Tag{{Key: aws.String(provision.TagExpiresAt), Value: aws.String(expired)}}
	client := &fakeSweeperClient{pages: []*ec2.DescribeInstancesOutput{
		{
			NextToken: aws.String("next"),
			Reservations: []types.Reservation{{Instances: []types.Instance{{
				InstanceId: aws.String("i-1"),
				Tags:       tags,
			}}}},
		},
		{
			Reservations: []types.Reservation{{Instances: []types.Instance{{
				InstanceId: aws.String("i-2"),
				Tags:       tags,
			}}}},
		},
	}}

	terminated, err := sweep(context.Background(), client, now, 0)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(terminated) != 2 {
		t.Fatalf("terminated = %v", terminated)
	}
	if len(client.terminated) != 1 || len(client.terminated[0].InstanceIds) != 2 {
		t.Fatalf("terminate calls = %+v", client.terminated)
	}
}
