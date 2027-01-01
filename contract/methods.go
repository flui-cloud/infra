package contract

import "time"

type Labels map[string]string

type Money struct {
	Net      string `json:"net"`
	Gross    string `json:"gross,omitempty"`
	Currency string `json:"currency"`
}

// Connection

// Hosts are the names the module looks up to reach this account: without them
// Flui loses the provider.
type ConnectionReport struct {
	Account     Account             `json:"account"`
	Hosts       []string            `json:"hosts,omitempty"`
	Unavailable []MissingMethod     `json:"unavailable"`
	Locations   []Location          `json:"locations"`
	Limits      []Limit             `json:"limits"`
	Choices     map[string][]Choice `json:"choices,omitempty"`
	Warnings    []Warning           `json:"warnings"`
}

type AccountKind string

const (
	AccountStandard AccountKind = "standard"
	AccountTrial    AccountKind = "trial"
	AccountUnknown  AccountKind = "unknown"
)

// Account says which account this is. FromCredential marks a provider that
// does not tell: the fingerprint then changes when the credential does.
type Account struct {
	Fingerprint    string      `json:"fingerprint"`
	FromCredential bool        `json:"fromCredential,omitempty"`
	Label          string      `json:"label"`
	Kind           AccountKind `json:"kind"`
	EndsAt         *time.Time  `json:"endsAt,omitempty"`
	CreditLeft     *Money      `json:"creditLeft,omitempty"`
}

type MissingMethod struct {
	Method string `json:"method"`
	Reason string `json:"reason"`
}

type Location struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Zone        string   `json:"zone,omitempty"`
	Region      string   `json:"region,omitempty"`
	Country     string   `json:"country,omitempty"`
	CountryCode string   `json:"countryCode,omitempty"`
	Latitude    *float64 `json:"latitude,omitempty"`
	Longitude   *float64 `json:"longitude,omitempty"`
	Available   bool     `json:"available"`
}

type Limit struct {
	Name     string `json:"name"`
	Location string `json:"location,omitempty"`
	Used     int    `json:"used"`
	Max      int    `json:"max"`
}

type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type Warning struct {
	Code    string     `json:"code"`
	Message string     `json:"message"`
	At      *time.Time `json:"at,omitempty"`
}

// Catalogue

type MachinesParams struct {
	Location string `json:"location,omitempty"`
	Live     bool   `json:"live,omitempty"`
}

type MachinesResult struct {
	Machines []Machine `json:"machines"`
}

type Machine struct {
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	Description     string       `json:"description,omitempty"`
	VCPU            int          `json:"vcpu"`
	MemoryGb        float64      `json:"memoryGb"`
	Disk            Disk         `json:"disk"`
	CPU             string       `json:"cpu"`
	Architecture    Architecture `json:"architecture"`
	BareMetal       bool         `json:"bareMetal"`
	ManagedFirewall bool         `json:"managedFirewall"`
	Deprecation     *Deprecation `json:"deprecation,omitempty"`
	Offers          []Offer      `json:"offers"`
}

// Disk is the one of the system. SmallestGb is the least the provider makes,
// where a person chooses its size.
type Disk struct {
	Gb         int    `json:"gb"`
	SmallestGb int    `json:"smallestGb,omitempty"`
	Kind       string `json:"kind"`
}

type Deprecation struct {
	AnnouncedAt   *time.Time `json:"announcedAt,omitempty"`
	UnavailableAt *time.Time `json:"unavailableAt,omitempty"`
}

// Offer is a machine in one place. Available is absent when the provider does
// not say; Orderable is false when this account may not have it. Deprecation is
// for a provider that retires a machine one place at a time.
type Offer struct {
	Location    string       `json:"location"`
	Zones       []string     `json:"zones,omitempty"`
	Hourly      *Money       `json:"hourly,omitempty"`
	Monthly     *Money       `json:"monthly,omitempty"`
	Available   *bool        `json:"available,omitempty"`
	Orderable   bool         `json:"orderable"`
	Reason      string       `json:"reason,omitempty"`
	Deprecation *Deprecation `json:"deprecation,omitempty"`
}

type PricesParams struct {
	Location string `json:"location,omitempty"`
}

// PricesResult is what one location charges beside the machines. The address is
// the public one a server is born with, and a system disk that is billed costs
// what a volume does.
type PricesResult struct {
	VATRate            string `json:"vatRate,omitempty"`
	VolumePerGbMonth   *Money `json:"volumePerGbMonth,omitempty"`
	AddressPerHour     *Money `json:"addressPerHour,omitempty"`
	AddressPerMonth    *Money `json:"addressPerMonth,omitempty"`
	OutboundTrafficPer *Money `json:"outboundTrafficPerGb,omitempty"`
}

// Servers

type ServerStatus string

const (
	ServerCreating   ServerStatus = "creating"
	ServerStarting   ServerStatus = "starting"
	ServerRunning    ServerStatus = "running"
	ServerStopping   ServerStatus = "stopping"
	ServerStopped    ServerStatus = "stopped"
	ServerRebuilding ServerStatus = "rebuilding"
	ServerDeleting   ServerStatus = "deleting"
	ServerFailed     ServerStatus = "error"
	ServerUnknown    ServerStatus = "unknown"
)

type Server struct {
	Ref
	Name           string           `json:"name"`
	Machine        string           `json:"machine"`
	Zone           string           `json:"zone,omitempty"`
	Architecture   Architecture     `json:"architecture,omitempty"`
	Status         ServerStatus     `json:"status"`
	ProviderStatus string           `json:"providerStatus"`
	StatusReason   string           `json:"statusReason,omitempty"`
	Rescue         bool             `json:"rescue"`
	Addresses      Addresses        `json:"addresses"`
	Labels         Labels           `json:"labels"`
	InitialUser    string           `json:"initialUser"`
	CreatedAt      *time.Time       `json:"createdAt,omitempty"`
	Volumes        []AttachedVolume `json:"volumes"`
}

type Addresses struct {
	Public4         string           `json:"public4,omitempty"`
	Public4Survives bool             `json:"public4Survives"`
	Public6         string           `json:"public6,omitempty"`
	Private         []PrivateAddress `json:"private"`
}

type PrivateAddress struct {
	Network string `json:"network"`
	IP      string `json:"ip"`
}

type AttachedVolume struct {
	Ref
	Role   string `json:"role"`
	Device string `json:"device"`
	SizeGb int    `json:"sizeGb"`
}

type ListParams struct {
	Labels Labels `json:"labels,omitempty"`
}

type RefParams struct {
	Ref Ref `json:"ref"`
}

type ServersResult struct {
	Servers []Server `json:"servers"`
}

type CreateServerParams struct {
	Name      string           `json:"name"`
	Machine   string           `json:"machine"`
	Location  string           `json:"location"`
	Zone      string           `json:"zone,omitempty"`
	Image     Image            `json:"image"`
	SSHKeys   []ServerKey      `json:"sshKeys"`
	Bootstrap *Bootstrap       `json:"bootstrap,omitempty"`
	DiskGb    int              `json:"diskGb,omitempty"`
	Networks  []ServerNetwork  `json:"networks,omitempty"`
	Firewalls []Ref            `json:"firewalls,omitempty"`
	Volumes   []VolumeToCreate `json:"volumes,omitempty"`
	// PublicAddress is empty for the one the provider gives by itself.
	PublicAddress PublicAddress `json:"publicAddress,omitempty"`
	Labels        Labels        `json:"labels,omitempty"`
}

// PublicAddress is what a new server is reached with from the internet.
type PublicAddress string

const (
	// NoAddress leaves the server on its private network only.
	NoAddress PublicAddress = "none"
	// FixedAddress outlives a stop and can be moved to another server. It goes
	// with the server that holds it when that is deleted.
	FixedAddress PublicAddress = "fixed"
)

// FixedPublicAddress is one that can be moved.
type FixedPublicAddress struct {
	Ref
	IP     string `json:"ip"`
	Server string `json:"server,omitempty"`
	Labels Labels `json:"labels"`
}

type AddressesResult struct {
	Addresses []FixedPublicAddress `json:"addresses"`
}

// MoveAddressParams names the server that takes the address, whoever has it.
// The provider may give the one that loses it an ordinary address in its place:
// both have to be read again.
type MoveAddressParams struct {
	Ref    Ref `json:"ref"`
	Server Ref `json:"server"`
}

type ServerKey struct {
	Name      string `json:"name"`
	PublicKey string `json:"publicKey"`
	Ref       *Ref   `json:"ref,omitempty"`
}

type Bootstrap struct {
	Script string `json:"script"`
}

type ServerNetwork struct {
	Ref     Ref              `json:"ref"`
	Subnet  string           `json:"subnet,omitempty"`
	Address *AssignedAddress `json:"address,omitempty"`
}

type AssignedAddress struct {
	IP      string   `json:"ip"`
	Prefix  int      `json:"prefix"`
	Gateway string   `json:"gateway,omitempty"`
	DNS     []string `json:"dns,omitempty"`
}

type VolumeToCreate struct {
	Role   string `json:"role"`
	Name   string `json:"name"`
	SizeGb int    `json:"sizeGb"`
	Labels Labels `json:"labels,omitempty"`
}

type PowerParams struct {
	Ref Ref    `json:"ref"`
	To  string `json:"to"`
}

// SSH keys

// SSHKey has no labels when the provider keeps none, which is not the same as
// having none on this key.
type SSHKey struct {
	Ref
	Name        string     `json:"name"`
	PublicKey   string     `json:"publicKey,omitempty"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	Labels      Labels     `json:"labels,omitzero"`
	CreatedAt   *time.Time `json:"createdAt,omitempty"`
}

type SSHKeysResult struct {
	Keys []SSHKey `json:"keys"`
}

type EnsureSSHKeyParams struct {
	Name      string `json:"name"`
	PublicKey string `json:"publicKey"`
	Labels    Labels `json:"labels,omitempty"`
}

// EnsureSSHKeyResult says whether the key was made now. Flui only ever deletes
// a key it made.
type EnsureSSHKeyResult struct {
	Key     SSHKey `json:"key"`
	Created bool   `json:"created"`
}

// Networks

type Network struct {
	Ref
	Name      string     `json:"name"`
	Range     string     `json:"range"`
	Subnets   []Subnet   `json:"subnets"`
	Servers   []string   `json:"servers"`
	Labels    Labels     `json:"labels,omitzero"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

type Subnet struct {
	ID       string `json:"id,omitempty"`
	Range    string `json:"range"`
	Location string `json:"location"`
	Gateway  string `json:"gateway,omitempty"`
}

type NetworksResult struct {
	Networks []Network `json:"networks"`
}

type CreateNetworkParams struct {
	Name     string         `json:"name"`
	Range    string         `json:"range"`
	Location string         `json:"location"`
	Subnets  []SubnetParams `json:"subnets,omitempty"`
	Labels   Labels         `json:"labels,omitempty"`
}

type SubnetParams struct {
	Range    string `json:"range,omitempty"`
	Location string `json:"location"`
}

type ChangeSubnetParams struct {
	Ref    Ref          `json:"ref"`
	Subnet SubnetParams `json:"subnet"`
}

type ServerNetworkParams struct {
	Ref     Ref              `json:"ref"`
	Server  Ref              `json:"server"`
	Address *AssignedAddress `json:"address,omitempty"`
}

// Firewalls

type Rule struct {
	Description string   `json:"description"`
	Direction   string   `json:"direction"`
	Protocol    string   `json:"protocol"`
	Port        string   `json:"port,omitempty"`
	Peers       []string `json:"peers"`
}

type Firewall struct {
	Ref
	Name    string   `json:"name"`
	Rules   []Rule   `json:"rules"`
	Labels  Labels   `json:"labels"`
	Servers []string `json:"servers"`
}

type FirewallsResult struct {
	Firewalls []Firewall `json:"firewalls"`
}

type CreateFirewallParams struct {
	Name     string `json:"name"`
	Rules    []Rule `json:"rules"`
	Location string `json:"location,omitempty"`
	Network  *Ref   `json:"network,omitempty"`
	Labels   Labels `json:"labels,omitempty"`
}

type SetRulesParams struct {
	Ref   Ref    `json:"ref"`
	Rules []Rule `json:"rules"`
}

type FirewallServersParams struct {
	Ref     Ref   `json:"ref"`
	Servers []Ref `json:"servers"`
}

// Volumes

type Volume struct {
	Ref
	Name      string     `json:"name"`
	SizeGb    int        `json:"sizeGb"`
	Server    string     `json:"server,omitempty"`
	Device    string     `json:"device,omitempty"`
	Labels    Labels     `json:"labels"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

type VolumesResult struct {
	Volumes []Volume `json:"volumes"`
}

type ExpandVolumeParams struct {
	Ref    Ref `json:"ref"`
	SizeGb int `json:"sizeGb"`
}

// Console and rescue

type ConsoleParams struct {
	Ref   Ref `json:"ref"`
	Lines int `json:"lines,omitempty"`
}

type ConsoleOutput struct {
	Text string `json:"text"`
}

type ConsoleURL struct {
	URL string `json:"url"`
}

type RescueResult struct {
	System      string `json:"system"`
	InitialUser string `json:"initialUser"`
}
