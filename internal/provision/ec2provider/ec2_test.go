package ec2provider

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"vst-browser-demo/internal/provision"
)

type fakeSSM struct {
	input  *ssm.GetParameterInput
	output *ssm.GetParameterOutput
	err    error
}

func (f *fakeSSM) GetParameter(_ context.Context, input *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	f.input = input
	return f.output, f.err
}

type fakeEC2 struct {
	runInput       *ec2.RunInstancesInput
	runOutput      *ec2.RunInstancesOutput
	describeInputs []*ec2.DescribeInstancesInput
	describePages  []*ec2.DescribeInstancesOutput
	createTags     []*ec2.CreateTagsInput
	terminate      []*ec2.TerminateInstancesInput
}

func (f *fakeEC2) RunInstances(_ context.Context, input *ec2.RunInstancesInput, _ ...func(*ec2.Options)) (*ec2.RunInstancesOutput, error) {
	f.runInput = input
	return f.runOutput, nil
}

func (f *fakeEC2) DescribeInstances(_ context.Context, input *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	f.describeInputs = append(f.describeInputs, input)
	index := len(f.describeInputs) - 1
	if index >= len(f.describePages) {
		return &ec2.DescribeInstancesOutput{}, nil
	}
	return f.describePages[index], nil
}

func (f *fakeEC2) CreateTags(_ context.Context, input *ec2.CreateTagsInput, _ ...func(*ec2.Options)) (*ec2.CreateTagsOutput, error) {
	f.createTags = append(f.createTags, input)
	return &ec2.CreateTagsOutput{}, nil
}

func (f *fakeEC2) TerminateInstances(_ context.Context, input *ec2.TerminateInstancesInput, _ ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error) {
	f.terminate = append(f.terminate, input)
	return &ec2.TerminateInstancesOutput{}, nil
}

func TestLaunchUsesOneTimeSpotAndLifecycleTags(t *testing.T) {
	now := time.Unix(1_800_000_500, 0)
	deadline := now.Add(15 * time.Minute)
	client := &fakeEC2{runOutput: &ec2.RunInstancesOutput{Instances: []types.Instance{{
		InstanceId: aws.String("i-123"),
		State:      &types.InstanceState{Name: types.InstanceStateNamePending},
		LaunchTime: &now,
	}}}}
	provisioner := newWithClient(client, RuntimeConfig{
		LaunchTemplateID: "lt-123",
		Owner:            "gateway-a",
		SubnetIDs:        []string{"subnet-a", "subnet-b"},
	})
	provisioner.now = func() time.Time { return now }

	instances, err := provisioner.Launch(context.Background(), provision.LaunchRequest{
		Count:       1,
		ClientToken: "launch-token",
		Deadline:    deadline,
	})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if len(instances) != 1 || instances[0].ID != "i-123" {
		t.Fatalf("instances = %+v", instances)
	}
	input := client.runInput
	if aws.ToInt32(input.MinCount) != 1 || aws.ToInt32(input.MaxCount) != 1 {
		t.Fatalf("counts = %d/%d", aws.ToInt32(input.MinCount), aws.ToInt32(input.MaxCount))
	}
	if input.InstanceMarketOptions == nil || input.InstanceMarketOptions.MarketType != types.MarketTypeSpot {
		t.Fatalf("market options = %+v", input.InstanceMarketOptions)
	}
	if input.InstanceType != "" {
		t.Fatalf("instance type override = %q", input.InstanceType)
	}
	spot := input.InstanceMarketOptions.SpotOptions
	if spot == nil || spot.SpotInstanceType != types.SpotInstanceTypeOneTime ||
		spot.InstanceInterruptionBehavior != types.InstanceInterruptionBehaviorTerminate {
		t.Fatalf("spot options = %+v", spot)
	}
	if input.InstanceInitiatedShutdownBehavior != types.ShutdownBehaviorTerminate {
		t.Fatalf("shutdown behavior = %q", input.InstanceInitiatedShutdownBehavior)
	}
	if input.LaunchTemplate == nil || aws.ToString(input.LaunchTemplate.LaunchTemplateId) != "lt-123" {
		t.Fatalf("launch template = %+v", input.LaunchTemplate)
	}
	if subnet := aws.ToString(input.SubnetId); subnet != "subnet-a" && subnet != "subnet-b" {
		t.Fatalf("subnet = %q", subnet)
	}
	tags := input.TagSpecifications[0].Tags
	values := make(map[string]string, len(tags))
	for _, tag := range tags {
		values[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	if values[provision.TagManaged] != "true" || values[provision.TagOwner] != "gateway-a" {
		t.Fatalf("tags = %v", values)
	}
	if values[provision.TagExpiresAt] != deadline.UTC().Format(time.RFC3339) {
		t.Fatalf("expiry tag = %q", values[provision.TagExpiresAt])
	}
}

func TestListParsesLifecycleTagsAndPaginates(t *testing.T) {
	expiry := time.Unix(1_800_001_000, 0)
	client := &fakeEC2{describePages: []*ec2.DescribeInstancesOutput{
		{
			NextToken: aws.String("next"),
			Reservations: []types.Reservation{{Instances: []types.Instance{{
				InstanceId: aws.String("i-1"),
				State:      &types.InstanceState{Name: types.InstanceStateNameRunning},
				Tags: []types.Tag{
					{Key: aws.String(provision.TagCreatedAt), Value: aws.String(time.Unix(1_800_000_000, 0).UTC().Format(time.RFC3339))},
					{Key: aws.String(provision.TagExpiresAt), Value: aws.String(expiry.UTC().Format(time.RFC3339))},
				},
			}}}},
		},
		{
			Reservations: []types.Reservation{{Instances: []types.Instance{{
				InstanceId: aws.String("i-2"),
				State:      &types.InstanceState{Name: types.InstanceStateNamePending},
			}}}},
		},
	}}
	provisioner := newWithClient(client, RuntimeConfig{LaunchTemplateID: "lt-123", Owner: "gateway-a"})

	instances, err := provisioner.List(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(instances) != 2 {
		t.Fatalf("instances = %+v", instances)
	}
	if instances[0].ID != "i-1" || !instances[0].ExpiresAt.Equal(expiry) {
		t.Fatalf("first instance = %+v", instances[0])
	}
	if instances[1].ID != "i-2" || !instances[1].ExpiresAt.IsZero() {
		t.Fatalf("second instance = %+v", instances[1])
	}
	if len(client.describeInputs) != 2 || aws.ToString(client.describeInputs[1].NextToken) != "next" {
		t.Fatalf("describe pagination = %+v", client.describeInputs)
	}
}

func TestRenewAndTerminate(t *testing.T) {
	client := &fakeEC2{}
	provisioner := newWithClient(client, RuntimeConfig{LaunchTemplateID: "lt-123", Owner: "gateway-a"})
	until := time.Unix(1_800_002_000, 0)

	if err := provisioner.Renew(context.Background(), []string{"i-1", "i-2"}, until); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if len(client.createTags) != 1 || len(client.createTags[0].Resources) != 2 {
		t.Fatalf("create tags = %+v", client.createTags)
	}
	if got := aws.ToString(client.createTags[0].Tags[0].Value); got != until.UTC().Format(time.RFC3339) {
		t.Fatalf("renew value = %q", got)
	}

	if err := provisioner.Terminate(context.Background(), []string{"i-1", "i-2"}); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	if len(client.terminate) != 1 || len(client.terminate[0].InstanceIds) != 2 {
		t.Fatalf("terminate = %+v", client.terminate)
	}
}

func TestLoadRuntimeConfigFromSSM(t *testing.T) {
	client := &fakeSSM{output: &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{
		Value: aws.String(`{
			"launch_template_id": "lt-123",
			"launch_template_version": "$Latest",
			"subnet_ids": ["subnet-a", "subnet-b"],
			"instance_owner": "owner-a"
		}`),
	}}}

	runtime, err := loadRuntimeConfig(context.Background(), client, "/vst/gateway-aws")
	if err != nil {
		t.Fatalf("load runtime config: %v", err)
	}
	if runtime.LaunchTemplateID != "lt-123" || runtime.LaunchTemplateVersion != "$Latest" ||
		runtime.Owner != "owner-a" || len(runtime.SubnetIDs) != 2 {
		t.Fatalf("runtime config = %+v", runtime)
	}
	if aws.ToString(client.input.Name) != "/vst/gateway-aws" || !aws.ToBool(client.input.WithDecryption) {
		t.Fatalf("SSM input = %+v", client.input)
	}
}

func TestLoadRuntimeConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		output *ssm.GetParameterOutput
	}{
		{name: "nil output"},
		{name: "nil parameter", output: &ssm.GetParameterOutput{}},
		{name: "empty value", output: &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String("")}}},
		{name: "invalid json", output: &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String("{")}}},
		{name: "missing launch template", output: &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String(`{"instance_owner":"owner-a"}`)}}},
		{name: "missing owner", output: &ssm.GetParameterOutput{Parameter: &ssmtypes.Parameter{Value: aws.String(`{"launch_template_id":"lt-123"}`)}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := loadRuntimeConfig(context.Background(), &fakeSSM{output: test.output}, "/vst/gateway-aws"); err == nil {
				t.Fatal("invalid runtime config was accepted")
			}
		})
	}
}

func TestNewRequiresConfigParameter(t *testing.T) {
	if _, err := New(context.Background(), Options{}); err == nil {
		t.Fatal("expected missing config parameter error")
	}
}
