package oracle

import (
	_ "embed"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
)

//go:embed storage_guide.json
var storageGuide []byte

// storagePrice is the same everywhere, per GB and month. The first 10 GB are free.
const storagePrice = "0.0255"

// storage waits for a new key: one made on 2027-01-01 was refused, as if its
// secret was wrong, for four and a half minutes.
func storage() *contract.ObjectStorageRule {
	r := &contract.ObjectStorageRule{Name: "Oracle Object Storage", Provisioning: "key_required", ForcePathStyle: true, DefaultLocation: "eu-frankfurt-1", SettlesIn: 480,
		Price: &contract.StoragePrice{Currency: "USD", Source: "Oracle Cloud price list, Object Storage, after the first 10 GB", ReadOn: "2027-01-01"},
		Connection: &contract.ConnectionForm{Kind: "access_key", Guide: module.Guide(storageGuide), Fields: []contract.ConnectionField{
			{Key: "accessKey", Label: "Access key", ProviderLabel: "Access key", Hint: "Oracle Cloud console → the user flui-backups → Customer secret keys",
				Required: true, Format: contract.FormatText},
			{Key: "secretKey", Label: "Secret key", ProviderLabel: "Secret key", Hint: "Shown once, when the key was generated",
				Secret: true, Required: true, Format: contract.FormatText},
			{Key: "namespace", Label: "Object storage namespace", ProviderLabel: "Object storage namespace", Hint: "Oracle Cloud console → your profile → Tenancy",
				Required: true, Format: contract.FormatText},
		}}}
	for _, p := range places {
		r.Locations = append(r.Locations, contract.StorageLocation{ID: p.id, Name: p.name, PerGbMonth: storagePrice,
			Endpoint: "https://{namespace}.compat.objectstorage." + p.id + ".oci.customer-oci.com"})
	}
	return r
}
