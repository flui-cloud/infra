package aws

import (
	"context"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
)

type User struct {
	Name    string
	Created time.Time
	Tags    Tags
}

func user(u types.User) User {
	out := User{Name: sdk.ToString(u.UserName), Created: sdk.ToTime(u.CreateDate), Tags: Tags{}}
	for _, t := range u.Tags {
		out.Tags[sdk.ToString(t.Key)] = sdk.ToString(t.Value)
	}
	return out
}

// User reads one with its tags, which a list leaves out.
func (c Client) User(ctx context.Context, name string) (User, error) {
	out, err := Ask(ctx, c.IAM().GetUser, &iam.GetUserInput{UserName: &name})
	if err != nil || out.User == nil {
		return User{}, err
	}
	return user(*out.User), nil
}

func (c Client) Users(ctx context.Context, path string) ([]User, error) {
	out := []User{}
	pages := iam.NewListUsersPaginator(c.IAM(), &iam.ListUsersInput{PathPrefix: &path, MaxItems: sdk.Int32(1000)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, refusal(ctx, err)
		}
		for _, u := range page.Users {
			out = append(out, user(u))
		}
	}
	return out, nil
}

type AccessKey struct{ ID, Secret string }

func (c Client) AccessKeys(ctx context.Context, user string) ([]AccessKey, error) {
	said, err := Ask(ctx, c.IAM().ListAccessKeys, &iam.ListAccessKeysInput{UserName: &user})
	if err != nil {
		return nil, err
	}
	out := []AccessKey{}
	for _, k := range said.AccessKeyMetadata {
		out = append(out, AccessKey{ID: sdk.ToString(k.AccessKeyId)})
	}
	return out, nil
}

func (c Client) CreateAccessKey(ctx context.Context, user string) (AccessKey, error) {
	said, err := Ask(ctx, c.IAM().CreateAccessKey, &iam.CreateAccessKeyInput{UserName: &user})
	if err != nil || said.AccessKey == nil {
		return AccessKey{}, err
	}
	return AccessKey{ID: sdk.ToString(said.AccessKey.AccessKeyId), Secret: sdk.ToString(said.AccessKey.SecretAccessKey)}, nil
}

func (c Client) DeleteAccessKey(ctx context.Context, user, id string) error {
	return Tell(ctx, c.IAM().DeleteAccessKey, &iam.DeleteAccessKeyInput{UserName: &user, AccessKeyId: &id})
}
