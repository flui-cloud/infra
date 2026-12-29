package aws

import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/flui-cloud/infra/aws"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// A storage key belongs to a user of its own, who may use one bucket and
// nothing else. All of them are under one path.
const (
	usersPath  = "/flui/"
	policyName = "flui-bucket"
)

func storageLocations(ctx context.Context, c *protocol.Connection, _ module.None) (contract.StorageLocationsResult, error) {
	out := contract.StorageLocationsResult{Locations: []contract.StorageLocation{}}
	add := func(id, name string) {
		out.Locations = append(out.Locations, contract.StorageLocation{ID: id, Name: name, Endpoint: "https://s3." + id + ".amazonaws.com"})
	}
	if c == nil || c.Settings["accessKeyId"] == "" {
		for _, p := range places {
			add(p.id, p.name)
		}
		return out, nil
	}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	regions, err := a.regions(ctx)
	for _, r := range regions {
		add(r, location(r).Name)
	}
	return out, err
}

type issueState struct {
	// Ready is when IAM can be trusted to know the user everywhere.
	Ready int64 `json:"ready,omitempty"`
}

type issuing = steps.Op[contract.IssueKeyParams, issueState]

var aBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// userName fits what IAM takes and is the same at every try.
func userName(op *issuing) string {
	return "flui-" + hash(op.Installation+"\n"+op.Key, 24)
}

func userResource(u aws.User) *contract.Resource {
	tags := u.Tags.Map()
	return &contract.Resource{Ref: contract.Ref{ID: u.Name}, Type: contract.TypeIdentity, Name: tags[nameTag], Role: tags[contract.LabelRole],
		Key: tags[contract.LabelKey], CreatedAt: u.Created}
}

func policy(bucket string) string {
	where := "arn:aws:s3:::" + bucket
	text, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []map[string]any{
		{"Effect": "Allow", "Action": []string{"s3:ListBucket", "s3:GetBucketLocation", "s3:ListBucketMultipartUploads", "s3:CreateBucket",
			"s3:GetLifecycleConfiguration", "s3:PutLifecycleConfiguration"}, "Resource": where},
		{"Effect": "Allow", "Action": []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"},
			"Resource": where + "/*"},
	}})
	return string(text)
}

var issueKey = flow("user", map[string]action[contract.IssueKeyParams, issueState]{
	"user": func(ctx context.Context, a account, op *issuing) (steps.Next, error) {
		if !aBucket.MatchString(op.Params.Bucket) {
			return steps.Next{}, protocol.Invalid("bucket", "%q is not the name of a bucket.", op.Params.Bucket)
		}
		name := userName(op)
		_, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeIdentity, Role: mainRole, Settle: settle,
			Find: func(ctx context.Context) (*contract.Resource, error) {
				u, err := a.User(ctx, name)
				if protocol.Is(err, protocol.NotFound) {
					return nil, nil
				}
				return userResource(u), err
			},
			Create: func(ctx context.Context) (*contract.Resource, error) {
				p := &iam.CreateUserInput{UserName: &name, Path: new(usersPath)}
				l := op.Labels(mainRole, nil)
				l[nameTag] = spoken(op.Params.Name)
				for _, k := range sorted(l) {
					p.Tags = append(p.Tags, types.Tag{Key: &k, Value: new(l[k])})
				}
				return &contract.Resource{Ref: contract.Ref{ID: name}, Name: op.Params.Name}, aws.Tell(ctx, a.IAM().CreateUser, p)
			}})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("policy"), nil
	},
	"policy": func(ctx context.Context, a account, op *issuing) (steps.Next, error) {
		user := op.Resource(contract.TypeIdentity, mainRole)
		err := aws.Tell(ctx, a.IAM().PutUserPolicy, &iam.PutUserPolicyInput{UserName: &user.ID, PolicyName: new(policyName), PolicyDocument: new(policy(op.Params.Bucket))})
		op.State.Ready = time.Now().Add(trust).UnixMilli()
		return early(op, steps.Go("key"), err, user)
	},
	// The secret is shown once. If the answer that carried it was lost, the key
	// found again is useless: it goes, and a new one is made.
	"key": func(ctx context.Context, a account, op *issuing) (steps.Next, error) {
		if time.Now().UnixMilli() < op.State.Ready {
			return waiting("Waiting for the permissions to be in place", "The permissions were not in place in time."), nil
		}
		user := op.Resource(contract.TypeIdentity, mainRole)
		there, err := a.AccessKeys(ctx, user.ID)
		if err != nil {
			return early(op, steps.Next{}, err, user)
		}
		for _, k := range there {
			if err := module.Gone(a.DeleteAccessKey(ctx, user.ID, k.ID)); err != nil {
				return steps.Next{}, err
			}
		}
		k, err := a.CreateAccessKey(ctx, user.ID)
		if err != nil {
			return early(op, steps.Next{}, err, user)
		}
		return steps.Finish(contract.IssuedKey{Ref: contract.Ref{ID: k.ID}, AccessKey: k.ID, SecretKey: k.Secret}), nil
	},
})

// dropUser takes away one thing per call. It says whether the user is gone.
func dropUser(ctx context.Context, a account, name string) (bool, error) {
	keys, err := a.AccessKeys(ctx, name)
	if protocol.Is(err, protocol.NotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if len(keys) > 0 {
		return false, module.Gone(a.DeleteAccessKey(ctx, name, keys[0].ID))
	}
	err = aws.Tell(ctx, a.IAM().DeleteUserPolicy, &iam.DeleteUserPolicyInput{UserName: &name, PolicyName: new(policyName)})
	if err = module.Gone(err); err != nil {
		return false, err
	}
	return true, module.Gone(aws.Tell(ctx, a.IAM().DeleteUser, &iam.DeleteUserInput{UserName: &name}))
}

// revokeKey deletes the user made for the key, and the key with it.
var revokeKey = flow("do", map[string]action[contract.RevokeKeyParams, none]{
	"do": func(ctx context.Context, a account, op *steps.Op[contract.RevokeKeyParams, none]) (steps.Next, error) {
		for _, r := range op.Params.Resources {
			if r.Type != contract.TypeIdentity {
				continue
			}
			u, err := a.User(ctx, r.ID)
			if protocol.Is(err, protocol.NotFound) {
				continue
			}
			if err != nil {
				return steps.Next{}, err
			}
			if u.Tags.Map()[contract.LabelInstallation] != op.Installation {
				return steps.Next{}, foreign(r.ID)
			}
			gone, err := dropUser(ctx, a, r.ID)
			if err != nil || !gone {
				return waiting("Taking the key away", "The key was not taken away in time."), err
			}
		}
		return steps.Finish(nil), nil
	},
})
