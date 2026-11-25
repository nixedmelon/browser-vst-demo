// Package ec2provider provisions disposable Spot workers directly with EC2
// RunInstances. The gateway owns launch, renewal, and termination; workers have
// no EC2 permissions.
package ec2provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/smithy-go"

	"vst-browser-demo/internal/provision"
)

const maxResourcesPerTagRequest = 1000

type Options struct {
	Region          string
	ConfigParameter string
}

type RuntimeConfig struct {
	LaunchTemplateID      string   `json:"launch_template_id"`
	LaunchTemplateVersion string   `json:"launch_template_version"`
	SubnetIDs             []string `json:"subnet_ids"`
	Owner                 string   `json:"instance_owner"`
}

type parameterClient interface {
	GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

type ec2Client interface {
	RunInstances(context.Context, *ec2.RunInstancesInput, ...func(*ec2.Options)) (*ec2.RunInstancesOutput, error)
	StartInstances(context.Context, *ec2.StartInstancesInput, ...func(*ec2.Options)) (*ec2.StartInstancesOutput, error)
	StopInstances(context.Context, *ec2.StopInstancesInput, ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error)
	CancelSpotInstanceRequests(context.Context, *ec2.CancelSpotInstanceRequestsInput, ...func(*ec2.Options)) (*ec2.CancelSpotInstanceRequestsOutput, error)
	DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	CreateTags(context.Context, *ec2.CreateTagsInput, ...func(*ec2.Options)) (*ec2.CreateTagsOutput, error)
	TerminateInstances(context.Context, *ec2.TerminateInstancesInput, ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error)
}

type Provisioner struct {
	client ec2Client
	opts   RuntimeConfig
	now    func() time.Time
}

func New(ctx context.Context, opts Options) (*Provisioner, error) {
	if opts.ConfigParameter == "" {
		return nil, errors.New("aws config parameter is required")
	}
	loadOptions := []func(*config.LoadOptions) error{}
	if opts.Region != "" {
		loadOptions = append(loadOptions, config.WithRegion(opts.Region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, loadOptions...)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}
	runtime, err := loadRuntimeConfig(ctx, ssm.NewFromConfig(cfg), opts.ConfigParameter)
	if err != nil {
		return nil, err
	}
	return newWithClient(ec2.NewFromConfig(cfg), runtime), nil
}

func loadRuntimeConfig(ctx context.Context, client parameterClient, name string) (RuntimeConfig, error) {
	output, err := client.GetParameter(ctx, &ssm.GetParameterInput{
		Name:           aws.String(name),
		WithDecryption: aws.Bool(true),
	})
	if err != nil {
		return RuntimeConfig{}, fmt.Errorf("read aws config parameter %s: %w", name, err)
	}
	if output == nil || output.Parameter == nil || output.Parameter.Value == nil || *output.Parameter.Value == "" {
		return RuntimeConfig{}, fmt.Errorf("aws config parameter %s is empty", name)
	}
	var runtime RuntimeConfig
	if err := json.Unmarshal([]byte(*output.Parameter.Value), &runtime); err != nil {
		return RuntimeConfig{}, fmt.Errorf("parse aws config parameter %s: %w", name, err)
	}
	if err := validateRuntimeConfig(runtime); err != nil {
		return RuntimeConfig{}, err
	}
	return runtime, nil
}

func validateRuntimeConfig(runtime RuntimeConfig) error {
	if runtime.LaunchTemplateID == "" {
		return errors.New("aws config: launch_template_id is required")
	}
	if runtime.Owner == "" {
		return errors.New("aws config: instance_owner is required")
	}
	return nil
}

func newWithClient(client ec2Client, runtime RuntimeConfig) *Provisioner {
	if runtime.LaunchTemplateVersion == "" {
		runtime.LaunchTemplateVersion = "$Latest"
	}
	return &Provisioner{client: client, opts: runtime, now: time.Now}
}

func (p *Provisioner) Owner() string {
	return p.opts.Owner
}

func (p *Provisioner) Launch(ctx context.Context, request provision.LaunchRequest) ([]provision.Instance, error) {
	if request.Count <= 0 {
		return nil, nil
	}
	now := p.now()
	createdAt := request.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	tags := provision.Tags(p.opts.Owner, request.ClientToken, createdAt, request.Deadline)
	input := &ec2.RunInstancesInput{
		MinCount:    aws.Int32(int32(request.Count)),
		MaxCount:    aws.Int32(int32(request.Count)),
		ClientToken: aws.String(request.ClientToken),
		LaunchTemplate: &types.LaunchTemplateSpecification{
			LaunchTemplateId: aws.String(p.opts.LaunchTemplateID),
			Version:          aws.String(p.opts.LaunchTemplateVersion),
		},
		InstanceMarketOptions: &types.InstanceMarketOptionsRequest{
			MarketType: types.MarketTypeSpot,
			SpotOptions: &types.SpotMarketOptions{
				SpotInstanceType:             types.SpotInstanceTypePersistent,
				InstanceInterruptionBehavior: types.InstanceInterruptionBehaviorStop,
			},
		},
		InstanceInitiatedShutdownBehavior: types.ShutdownBehaviorStop,
		TagSpecifications: []types.TagSpecification{
			{
				ResourceType: types.ResourceTypeInstance,
				Tags:         tagList(tags),
			},
			{
				ResourceType: types.ResourceTypeSpotInstancesRequest,
				Tags:         tagList(tags),
			},
		},
	}
	if subnet := p.subnetFor(request.ClientToken); subnet != "" {
		input.SubnetId = aws.String(subnet)
	}
	output, err := p.client.RunInstances(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("run instances: %w", err)
	}
	instances := make([]provision.Instance, 0, len(output.Instances))
	for _, instance := range output.Instances {
		id := aws.ToString(instance.InstanceId)
		if id == "" {
			continue
		}
		state := ""
		if instance.State != nil {
			state = string(instance.State.Name)
		}
		createdAt := now
		if instance.LaunchTime != nil {
			createdAt = *instance.LaunchTime
		}
		instances = append(instances, provision.Instance{
			ID:        id,
			State:     state,
			CreatedAt: createdAt,
			ExpiresAt: request.Deadline,
		})
	}
	if len(instances) == 0 {
		return nil, errors.New("run instances returned no instances")
	}
	return instances, nil
}

func (p *Provisioner) Start(ctx context.Context, instanceIDs []string) error {
	for start := 0; start < len(instanceIDs); start += maxResourcesPerTagRequest {
		end := min(start+maxResourcesPerTagRequest, len(instanceIDs))
		_, err := p.client.StartInstances(ctx, &ec2.StartInstancesInput{
			InstanceIds: append([]string(nil), instanceIDs[start:end]...),
		})
		if err != nil {
			return fmt.Errorf("start instances: %w", err)
		}
	}
	return nil
}

// Hibernate stops a warm worker without hibernating it. A hibernated guest
// resumes with its old NFS client state, and the EFS mount is no longer usable;
// a plain stop boots the OS again so the mount unit remounts EFS, while the EBS
// volume preserves the Podman image cache.
func (p *Provisioner) Hibernate(ctx context.Context, instanceIDs []string) error {
	for start := 0; start < len(instanceIDs); start += maxResourcesPerTagRequest {
		end := min(start+maxResourcesPerTagRequest, len(instanceIDs))
		_, err := p.client.StopInstances(ctx, &ec2.StopInstancesInput{
			InstanceIds: append([]string(nil), instanceIDs[start:end]...),
		})
		if err != nil {
			return fmt.Errorf("stop warm instances: %w", err)
		}
	}
	return nil
}

// Terminate cancels the persistent Spot requests behind the instances before
// terminating them. A persistent request that is left active would relaunch a
// replacement instance after the original is terminated.
func (p *Provisioner) Terminate(ctx context.Context, instanceIDs []string) error {
	if err := p.cancelSpotRequests(ctx, instanceIDs); err != nil {
		return err
	}
	for start := 0; start < len(instanceIDs); start += maxResourcesPerTagRequest {
		end := min(start+maxResourcesPerTagRequest, len(instanceIDs))
		_, err := p.client.TerminateInstances(ctx, &ec2.TerminateInstancesInput{
			InstanceIds: append([]string(nil), instanceIDs[start:end]...),
		})
		if err != nil {
			var apiErr smithy.APIError
			if errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidInstanceID.NotFound" {
				continue
			}
			return fmt.Errorf("terminate instances: %w", err)
		}
	}
	return nil
}

func (p *Provisioner) cancelSpotRequests(ctx context.Context, instanceIDs []string) error {
	requestIDs := make([]string, 0, len(instanceIDs))
	seen := make(map[string]bool, len(instanceIDs))
	for start := 0; start < len(instanceIDs); start += maxResourcesPerTagRequest {
		end := min(start+maxResourcesPerTagRequest, len(instanceIDs))
		output, err := p.client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
			Filters: []types.Filter{{
				Name:   aws.String("instance-id"),
				Values: append([]string(nil), instanceIDs[start:end]...),
			}},
		})
		if err != nil {
			return fmt.Errorf("describe instances for spot requests: %w", err)
		}
		for _, reservation := range output.Reservations {
			for _, instance := range reservation.Instances {
				requestID := aws.ToString(instance.SpotInstanceRequestId)
				if requestID == "" || seen[requestID] {
					continue
				}
				seen[requestID] = true
				requestIDs = append(requestIDs, requestID)
			}
		}
	}

	for start := 0; start < len(requestIDs); start += maxResourcesPerTagRequest {
		end := min(start+maxResourcesPerTagRequest, len(requestIDs))
		if err := p.cancelSpotRequestBatch(ctx, requestIDs[start:end]); err != nil {
			return fmt.Errorf("cancel spot instance requests: %w", err)
		}
	}
	return nil
}

// cancelSpotRequestBatch cancels a batch and retries individually when EC2
// rejects the batch for an already-closed request, so one stale ID cannot
// prevent the remaining persistent requests from being cancelled.
func (p *Provisioner) cancelSpotRequestBatch(ctx context.Context, requestIDs []string) error {
	_, err := p.client.CancelSpotInstanceRequests(ctx, &ec2.CancelSpotInstanceRequestsInput{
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
		if err := p.cancelSpotRequestBatch(ctx, []string{requestID}); err != nil {
			return err
		}
	}
	return nil
}

func (p *Provisioner) Renew(ctx context.Context, instanceIDs []string, until time.Time) error {
	value := until.UTC().Format(time.RFC3339)
	for start := 0; start < len(instanceIDs); start += maxResourcesPerTagRequest {
		end := min(start+maxResourcesPerTagRequest, len(instanceIDs))
		_, err := p.client.CreateTags(ctx, &ec2.CreateTagsInput{
			Resources: append([]string(nil), instanceIDs[start:end]...),
			Tags: []types.Tag{{
				Key:   aws.String(provision.TagExpiresAt),
				Value: aws.String(value),
			}},
		})
		if err != nil {
			return fmt.Errorf("renew instance deadline: %w", err)
		}
	}
	return nil
}

func (p *Provisioner) List(ctx context.Context) ([]provision.Instance, error) {
	filters := []types.Filter{
		{Name: aws.String("tag:" + provision.TagManaged), Values: []string{"true"}},
		{Name: aws.String("tag:" + provision.TagOwner), Values: []string{p.opts.Owner}},
		{Name: aws.String("instance-state-name"), Values: []string{"pending", "running", "stopping", "stopped"}},
	}
	var instances []provision.Instance
	var nextToken *string
	for {
		output, err := p.client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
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
				expiresAt, _ := provision.Expiry(tags)
				createdAt := time.Time{}
				if value := tags[provision.TagCreatedAt]; value != "" {
					createdAt, _ = time.Parse(time.RFC3339, value)
				}
				if createdAt.IsZero() && instance.LaunchTime != nil {
					createdAt = *instance.LaunchTime
				}
				state := ""
				if instance.State != nil {
					state = string(instance.State.Name)
				}
				instances = append(instances, provision.Instance{
					ID:        id,
					State:     state,
					CreatedAt: createdAt,
					ExpiresAt: expiresAt,
				})
			}
		}
		if aws.ToString(output.NextToken) == "" {
			break
		}
		nextToken = output.NextToken
	}
	return instances, nil
}

func (p *Provisioner) Close() error {
	return nil
}

// subnetFor pins a client token to one subnet so a retried RunInstances call
// has identical parameters and remains idempotent. The controller rotates to a
// new client token when it wants to try another subnet.
func (p *Provisioner) subnetFor(clientToken string) string {
	if len(p.opts.SubnetIDs) == 0 {
		return ""
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(clientToken))
	return p.opts.SubnetIDs[int(hash.Sum32()%uint32(len(p.opts.SubnetIDs)))]
}

func tagList(tags map[string]string) []types.Tag {
	list := make([]types.Tag, 0, len(tags))
	for key, value := range tags {
		list = append(list, types.Tag{Key: aws.String(key), Value: aws.String(value)})
	}
	return list
}
