package aws

import (
	"context"
	_ "embed"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

//go:embed storage_guide.json
var storageGuide []byte

// storagePrices are for S3 Standard up to 50 TB, per GB and month.
var storagePrices = map[string]string{
	"eu-south-1":     "0.0240",
	"eu-central-1":   "0.0245",
	"eu-west-3":      "0.0240",
	"eu-west-1":      "0.0230",
	"eu-west-2":      "0.0240",
	"eu-north-1":     "0.0230",
	"eu-south-2":     "0.0230",
	"eu-central-2":   "0.02695",
	"us-east-1":      "0.0230",
	"us-east-2":      "0.0230",
	"us-west-1":      "0.0260",
	"us-west-2":      "0.0230",
	"ca-central-1":   "0.0250",
	"sa-east-1":      "0.0405",
	"ap-south-1":     "0.0250",
	"ap-southeast-1": "0.0250",
	"ap-southeast-2": "0.0250",
	"ap-northeast-1": "0.0250",
	"ap-northeast-2": "0.0250",
	"ap-northeast-3": "0.0250",
	"af-south-1":     "0.0274",
	"me-south-1":     "0.0250",
	"me-central-1":   "0.0250",
	"ap-east-1":      "0.0250",
	"ap-south-2":     "0.0250",
	"ap-southeast-3": "0.0250",
	"ap-southeast-4": "0.0250",
}

// optInRegions are off in an account until its owner turns them on.
var optInRegions = map[string]bool{
	"eu-south-1": true, "eu-south-2": true, "eu-central-2": true, "af-south-1": true, "me-south-1": true, "me-central-1": true,
	"ap-east-1": true, "ap-south-2": true, "ap-southeast-3": true, "ap-southeast-4": true,
}

func storageLocation(id, name string) contract.StorageLocation {
	return contract.StorageLocation{ID: id, Name: name, Endpoint: "https://s3." + id + ".amazonaws.com", PerGbMonth: storagePrices[id]}
}

func storage() *contract.ObjectStorageRule {
	r := &contract.ObjectStorageRule{Name: "Amazon S3", Provisioning: "key_required", DefaultLocation: "eu-central-1", SettlesIn: 20,
		Price: &contract.StoragePrice{Currency: "USD", Source: "Amazon S3 price list, S3 Standard, first 50 TB", ReadOn: "2027-01-01"},
		Connection: &contract.ConnectionForm{Kind: "access_key", Guide: module.Guide(storageGuide), Fields: []contract.ConnectionField{
			{Key: "accessKey", Label: "Access key ID", ProviderLabel: "AWS_ACCESS_KEY_ID", Hint: "AWS console → IAM → Users → flui-backups → Security credentials",
				Required: true, Format: contract.FormatText},
			{Key: "secretKey", Label: "Secret access key", ProviderLabel: "AWS_SECRET_ACCESS_KEY", Hint: "Shown once, when the access key was created",
				Secret: true, Required: true, Format: contract.FormatText},
		}}}
	for _, p := range places {
		l := storageLocation(p.id, p.name)
		l.OptIn = optInRegions[p.id]
		r.Locations = append(r.Locations, l)
	}
	return r
}

// storageLocations are the regions this account has turned on.
func storageLocations(ctx context.Context, c *protocol.Connection, _ module.None) (contract.StorageLocationsResult, error) {
	if c == nil || c.Settings["accessKeyId"] == "" {
		return contract.StorageLocationsResult{Locations: storage().Locations}, nil
	}
	out := contract.StorageLocationsResult{Locations: []contract.StorageLocation{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	regions, err := a.regions(ctx)
	for _, r := range regions {
		out.Locations = append(out.Locations, storageLocation(r, location(r).Name))
	}
	return out, err
}
