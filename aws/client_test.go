package aws

import "testing"

func TestEndpoints(t *testing.T) {
	for _, c := range []struct {
		service Service
		want    string
	}{
		{EC2("eu-south-1"), "https://ec2.eu-south-1.amazonaws.com/"},
		{EC2("cn-north-1"), "https://ec2.cn-north-1.amazonaws.com.cn/"},
		{IAM, "https://iam.amazonaws.com/"},
		{Pricing, "https://api.pricing.us-east-1.amazonaws.com/"},
		{FreeTier, "https://freetier.us-east-1.api.aws/"},
	} {
		if got := (Client{}).endpoint(c.service); got != c.want {
			t.Errorf("%s: %s", c.service.Name, got)
		}
	}
}
