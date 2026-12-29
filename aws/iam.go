package aws

import (
	"context"
	"net/url"
	"time"
)

// IAMTags are written differently from the ones of EC2.
type IAMTags []struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

func (t IAMTags) Map() map[string]string {
	out := make(map[string]string, len(t))
	for _, one := range t {
		out[one.Key] = one.Value
	}
	return out
}

type User struct {
	Name    string    `xml:"UserName"`
	Created time.Time `xml:"CreateDate"`
	Tags    IAMTags   `xml:"Tags>member"`
}

// User reads one with its tags, which a list leaves out.
func (c Client) User(ctx context.Context, name string) (User, error) {
	var out struct {
		User User `xml:"GetUserResult>User"`
	}
	err := c.Query(ctx, IAM, "GetUser", url.Values{"UserName": {name}}, &out)
	return out.User, err
}

func (c Client) Users(ctx context.Context, path string) ([]User, error) {
	out := []User{}
	p := url.Values{"PathPrefix": {path}, "MaxItems": {"1000"}}
	for {
		var page struct {
			Users  []User `xml:"ListUsersResult>Users>member"`
			More   bool   `xml:"ListUsersResult>IsTruncated"`
			Marker string `xml:"ListUsersResult>Marker"`
		}
		if err := c.Query(ctx, IAM, "ListUsers", p, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Users...)
		if !page.More {
			return out, nil
		}
		p.Set("Marker", page.Marker)
	}
}

type AccessKey struct {
	ID     string `xml:"AccessKeyId"`
	Secret string `xml:"SecretAccessKey"`
}

func (c Client) AccessKeys(ctx context.Context, user string) ([]AccessKey, error) {
	var out struct {
		Keys []AccessKey `xml:"ListAccessKeysResult>AccessKeyMetadata>member"`
	}
	err := c.Query(ctx, IAM, "ListAccessKeys", url.Values{"UserName": {user}}, &out)
	return out.Keys, err
}

func (c Client) CreateAccessKey(ctx context.Context, user string) (AccessKey, error) {
	var out struct {
		Key AccessKey `xml:"CreateAccessKeyResult>AccessKey"`
	}
	err := c.Query(ctx, IAM, "CreateAccessKey", url.Values{"UserName": {user}}, &out)
	return out.Key, err
}

func (c Client) DeleteAccessKey(ctx context.Context, user, id string) error {
	return c.Query(ctx, IAM, "DeleteAccessKey", url.Values{"UserName": {user}, "AccessKeyId": {id}}, nil)
}

// Identity is the account behind the key.
func (c Client) Identity(ctx context.Context) (account string, err error) {
	var out struct {
		Account string `xml:"GetCallerIdentityResult>Account"`
	}
	err = c.Query(ctx, STS, "GetCallerIdentity", nil, &out)
	return out.Account, err
}
