package contract

import "time"

type DNSZone struct {
	Ref
	Name    string `json:"name"`
	TTL     int    `json:"ttl"`
	Records int    `json:"records"`
	Status  string `json:"status"`
}

type DNSZonesResult struct {
	Zones []DNSZone `json:"zones"`
}

// DNSRecord is one value of one name. Labels is absent when the provider keeps
// none, so Flui cannot tell whose the record is.
type DNSRecord struct {
	ID     string `json:"id"`
	Zone   string `json:"zone"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Value  string `json:"value"`
	TTL    int    `json:"ttl"`
	Labels Labels `json:"labels,omitzero"`
}

type DNSRecordsParams struct {
	Zone string `json:"zone"`
	Name string `json:"name,omitempty"`
	Type string `json:"type,omitempty"`
}

type DNSRecordsResult struct {
	Records []DNSRecord `json:"records"`
}

type SetDNSParams struct {
	Zone   string   `json:"zone"`
	Name   string   `json:"name"`
	Type   string   `json:"type"`
	Values []string `json:"values"`
	TTL    int      `json:"ttl"`
	Labels Labels   `json:"labels,omitempty"`
}

type DNSRecordParams struct {
	Record DNSRecord `json:"record"`
}

type StorageLocation struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	// PerGbMonth is the published price, before tax.
	PerGbMonth string `json:"perGbMonth,omitempty"`
	// OptIn is a place the account has to turn on before using it.
	OptIn bool `json:"optIn,omitempty"`
}

type StorageLocationsResult struct {
	Locations []StorageLocation `json:"locations"`
}

type IssueKeyParams struct {
	Bucket   string `json:"bucket"`
	Location string `json:"location"`
	Name     string `json:"name"`
}

// IssuedKey carries the secret once: the provider does not show it again.
type IssuedKey struct {
	Ref
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
}

type RevokeKeyParams struct {
	Resources []Resource `json:"resources"`
}

type Traffic struct {
	OutboundBytes int64     `json:"outboundBytes"`
	InboundBytes  int64     `json:"inboundBytes"`
	IncludedBytes int64     `json:"includedBytes"`
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
}
