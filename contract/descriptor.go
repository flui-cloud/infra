package contract

// Descriptor is the static document signed and shipped with a module. Flui
// reads it without starting the process. LocatedIDs says that a volume or a
// network can only be found again together with its location.
type Descriptor struct {
	Schema           string             `json:"schema"`
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Version          string             `json:"version"`
	Contract         string             `json:"contract"`
	Description      string             `json:"description"`
	Logo             Logo               `json:"logo"`
	Links            Links              `json:"links"`
	Connection       ConnectionForm     `json:"connection"`
	Methods          []string           `json:"methods"`
	LocatedIDs       bool               `json:"locatedIds,omitempty"`
	Machines         MachineRules       `json:"machines"`
	Servers          *ServerRules       `json:"servers,omitempty"`
	Networks         *NetworkRules      `json:"networks,omitempty"`
	Firewall         FirewallRules      `json:"firewall"`
	Volumes          *VolumeRules       `json:"volumes,omitempty"`
	Billing          *BillingRules      `json:"billing,omitempty"`
	Locations        []KnownLocation    `json:"locations,omitempty"`
	HighAvailability []HALayout         `json:"highAvailability,omitempty"`
	DNS              *DNSRules          `json:"dns,omitempty"`
	ObjectStorage    *ObjectStorageRule `json:"objectStorage,omitempty"`
	Models           *ModelsRule        `json:"models,omitempty"`
	// Beta names the sections above that are offered as beta: "dns", "models".
	Beta []string `json:"beta,omitempty"`
}

type Logo struct {
	Type string `json:"type"`
	Data string `json:"data"`
}

type Links struct {
	Website       string `json:"website"`
	Documentation string `json:"documentation"`
	Credentials   string `json:"credentials,omitempty"`
	Pricing       string `json:"pricing,omitempty"`
	Support       string `json:"support,omitempty"`
	DNSDelegation string `json:"dnsDelegation,omitempty"`
}

type FieldFormat string

const (
	FormatText      FieldFormat = "text"
	FormatMultiline FieldFormat = "multiline"
	FormatJSON      FieldFormat = "json"
	FormatPEM       FieldFormat = "pem"
	FormatURL       FieldFormat = "url"
)

// ConnectionForm describes what a person fills in to connect an account.
type ConnectionForm struct {
	Kind    string            `json:"kind"`
	Expires bool              `json:"expires"`
	Fields  []ConnectionField `json:"fields"`
	Guide   *ConnectionGuide  `json:"guide,omitempty"`
}

// ConnectionField is one of them. SavedAs names the field an existing
// installation already keeps this value in.
type ConnectionField struct {
	Key           string      `json:"key"`
	Label         string      `json:"label"`
	ProviderLabel string      `json:"providerLabel"`
	Hint          string      `json:"hint"`
	Secret        bool        `json:"secret"`
	Required      bool        `json:"required"`
	Format        FieldFormat `json:"format"`
	SavedAs       string      `json:"savedAs,omitempty"`
}

type MachineRules struct {
	Catalogue         string         `json:"catalogue"`
	Architectures     []Architecture `json:"architectures"`
	LiveAvailability  bool           `json:"liveAvailability"`
	WithoutCredential bool           `json:"withoutCredential"`
}

type Architecture string

const (
	X86 Architecture = "x86"
	ARM Architecture = "arm"
)

type ServerRules struct {
	Bootstrap           BootstrapRules `json:"bootstrap"`
	InitialUser         string         `json:"initialUser"`
	Images              []Image        `json:"images"`
	PublicAddress       string         `json:"publicAddress"`
	AddressSurvivesStop bool           `json:"addressSurvivesStop"`
	// AddressChoices are what can be asked for in place of the ordinary one.
	AddressChoices []PublicAddress `json:"addressChoices"`
	Stop           bool            `json:"stop"`
	// StopCutsPower says that turning a server off here is pulling its plug, so
	// the caller has the operating system close first.
	StopCutsPower          bool `json:"stopCutsPower,omitempty"`
	AssignedNetworkAddress bool `json:"assignedNetworkAddress"`
}

// BootstrapRules says how the first script reaches a server. MaxBytes is what
// is left for Flui once the module has added its own part.
type BootstrapRules struct {
	Method   string `json:"method"`
	MaxBytes int    `json:"maxBytes"`
	Encoding string `json:"encoding"`
}

type Image struct {
	OS      string `json:"os"`
	Version string `json:"version"`
}

type NetworkRules struct {
	Scope              string        `json:"scope"`
	Zones              []NetworkZone `json:"zones"`
	Required           bool          `json:"required"`
	Subnets            bool          `json:"subnets"`
	SubnetPerZone      bool          `json:"subnetPerZone"`
	SharedAddressSpace bool          `json:"sharedAddressSpace"`
	Range              PrefixRange   `json:"range"`
	SubnetRange        PrefixRange   `json:"subnetRange"`
	Attach             string        `json:"attach"`
}

type NetworkZone struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Locations []string `json:"locations"`
}

type PrefixRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

type FirewallRules struct {
	Backend              string `json:"backend"`
	AllowlistSSH         bool   `json:"allowlistSsh"`
	BelongsTo            string `json:"belongsTo,omitempty"`
	Attach               string `json:"attach,omitempty"`
	OutboundRules        bool   `json:"outboundRules"`
	CoversPrivateTraffic bool   `json:"coversPrivateTraffic"`
}

type VolumeRules struct {
	Independent  bool `json:"independent"`
	ZoneBound    bool `json:"zoneBound"`
	OnlineExpand bool `json:"onlineExpand"`
	MinGb        int  `json:"minGb"`
	StepGb       int  `json:"stepGb"`
}

// BillingRules say what a server costs beside itself. AddressBilled and
// SystemDiskBilled are false where the price of the server covers them; where
// one is true and catalogue.prices gives no price for it, the price is unknown.
type BillingRules struct {
	Currency             string `json:"currency"`
	Cycle                string `json:"cycle"`
	StoppedServersBilled bool   `json:"stoppedServersBilled"`
	MonthlyCap           bool   `json:"monthlyCap"`
	VATIncluded          bool   `json:"vatIncluded"`
	AddressBilled        bool   `json:"addressBilled"`
	SystemDiskBilled     bool   `json:"systemDiskBilled"`
	MinimumHourly        string `json:"minimumHourly,omitempty"`
}

// KnownLocation is a location known without asking the provider. With a zone
// and a region it says where a server there sits; with a name it can be shown
// before an account is connected.
type KnownLocation struct {
	ID          string   `json:"id"`
	Zone        string   `json:"zone,omitempty"`
	Region      string   `json:"region,omitempty"`
	Name        string   `json:"name,omitempty"`
	Country     string   `json:"country,omitempty"`
	CountryCode string   `json:"countryCode,omitempty"`
	Latitude    *float64 `json:"latitude,omitempty"`
	Longitude   *float64 `json:"longitude,omitempty"`
}

type HALayout struct {
	Region    string   `json:"region"`
	Zones     []string `json:"zones"`
	DataZones []string `json:"dataZones"`
	Validated bool     `json:"validated"`
	Measured  bool     `json:"measured"`
}

// DNSRules say how Flui writes the records of a domain. With a connection the
// person can connect a key made only for that. Its fields are some of those of
// the account, so that the module opens both in the same way, unless KeyRequired
// says that the account opens no domains: then the key has fields of its own.
type DNSRules struct {
	// Name is how the provider calls it, where it is not its own name.
	Name       string          `json:"name,omitempty"`
	Labels     bool            `json:"labels"`
	Challenge  *DNSChallenge   `json:"challenge,omitempty"`
	Connection *ConnectionForm `json:"connection,omitempty"`
	// KeyRequired says that nothing works before that key is connected.
	KeyRequired bool `json:"keyRequired,omitempty"`
	// SettlesIn is how many seconds a key just made can take to be accepted.
	SettlesIn int `json:"settlesIn,omitempty"`
}

// DNSChallenge names a certificate solver Flui already knows how to install.
type DNSChallenge struct {
	Solver     string `json:"solver"`
	Group      string `json:"group"`
	Credential string `json:"credential"`
}

// ObjectStorageRule says how Flui gets a place for backups. With key_required
// the person connects a key made for storage, and Flui makes the buckets with
// it. They are all named after BackupBuckets, so the key can be kept to them.
type ObjectStorageRule struct {
	// Name is how the provider calls it, where it is not its own name.
	Name           string          `json:"name,omitempty"`
	Provisioning   string          `json:"provisioning"`
	ForcePathStyle bool            `json:"forcePathStyle"`
	Connection     *ConnectionForm `json:"connection,omitempty"`
	// Locations are the ones known without an account. An endpoint can name a
	// field of Connection between braces.
	Locations       []StorageLocation `json:"locations,omitempty"`
	DefaultLocation string            `json:"defaultLocation,omitempty"`
	Price           *StoragePrice     `json:"price,omitempty"`
	// SettlesIn is how many seconds a key just made can still be refused for.
	SettlesIn int `json:"settlesIn,omitempty"`
}

// BackupBuckets is how the name of every bucket Flui makes for backups starts.
const BackupBuckets = "flui-backups-"

// StoragePrice is where the prices of the locations come from.
type StoragePrice struct {
	Currency string `json:"currency"`
	Source   string `json:"source"`
	// ReadOn is the day they were read.
	ReadOn string `json:"readOn"`
}
