// Command contract-ts writes the TypeScript side of the contract.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

type method struct {
	name           string
	params, result any
	stepped        bool
}

var nothing = module.None{}

var methods = []method{
	{"connection.check", nothing, contract.ConnectionReport{}, false},
	{"catalogue.machines", contract.MachinesParams{}, contract.MachinesResult{}, false},
	{"catalogue.prices", contract.PricesParams{}, contract.PricesResult{}, false},
	{"servers.list", contract.ListParams{}, contract.ServersResult{}, false},
	{"servers.get", contract.RefParams{}, contract.Server{}, false},
	{"servers.create", contract.CreateServerParams{}, contract.Server{}, true},
	{"servers.delete", contract.RefParams{}, nothing, true},
	{"servers.power", contract.PowerParams{}, contract.Server{}, true},
	{"addresses.list", contract.ListParams{}, contract.AddressesResult{}, false},
	{"addresses.move", contract.MoveAddressParams{}, contract.FixedPublicAddress{}, true},
	{"sshKeys.list", nothing, contract.SSHKeysResult{}, false},
	{"sshKeys.ensure", contract.EnsureSSHKeyParams{}, contract.EnsureSSHKeyResult{}, false},
	{"sshKeys.delete", contract.RefParams{}, nothing, false},
	{"networks.list", contract.ListParams{}, contract.NetworksResult{}, false},
	{"networks.get", contract.RefParams{}, contract.Network{}, false},
	{"networks.create", contract.CreateNetworkParams{}, contract.Network{}, true},
	{"networks.delete", contract.RefParams{}, nothing, true},
	{"networks.addSubnet", contract.ChangeSubnetParams{}, contract.Network{}, true},
	{"networks.deleteSubnet", contract.ChangeSubnetParams{}, contract.Network{}, true},
	{"networks.attachServer", contract.ServerNetworkParams{}, contract.Server{}, true},
	{"networks.detachServer", contract.ServerNetworkParams{}, contract.Server{}, true},
	{"firewalls.list", contract.ListParams{}, contract.FirewallsResult{}, false},
	{"firewalls.get", contract.RefParams{}, contract.Firewall{}, false},
	{"firewalls.create", contract.CreateFirewallParams{}, contract.Firewall{}, true},
	{"firewalls.setRules", contract.SetRulesParams{}, contract.Firewall{}, true},
	{"firewalls.attach", contract.FirewallServersParams{}, nothing, true},
	{"firewalls.detach", contract.FirewallServersParams{}, nothing, true},
	{"firewalls.delete", contract.RefParams{}, nothing, true},
	{"volumes.list", contract.ListParams{}, contract.VolumesResult{}, false},
	{"volumes.get", contract.RefParams{}, contract.Volume{}, false},
	{"volumes.expand", contract.ExpandVolumeParams{}, contract.Volume{}, true},
	{"volumes.detach", contract.RefParams{}, contract.Volume{}, true},
	{"volumes.delete", contract.RefParams{}, nothing, true},
	{"dns.zones", nothing, contract.DNSZonesResult{}, false},
	{"dns.records", contract.DNSRecordsParams{}, contract.DNSRecordsResult{}, false},
	{"dns.set", contract.SetDNSParams{}, contract.DNSRecordsResult{}, false},
	{"dns.create", contract.DNSRecordParams{}, contract.DNSRecord{}, false},
	{"dns.update", contract.DNSRecordParams{}, contract.DNSRecord{}, false},
	{"dns.delete", contract.DNSRecordParams{}, nothing, false},
	{"objectStorage.locations", nothing, contract.StorageLocationsResult{}, false},
	{"objectStorage.issueKey", contract.IssueKeyParams{}, contract.IssuedKey{}, true},
	{"objectStorage.revokeKey", contract.RevokeKeyParams{}, nothing, true},
	{"console.output", contract.ConsoleParams{}, contract.ConsoleOutput{}, false},
	{"console.url", contract.RefParams{}, contract.ConsoleURL{}, false},
	{"rescue.enter", contract.RefParams{}, contract.RescueResult{}, true},
	{"rescue.leave", contract.RefParams{}, nothing, true},
	{"usage.traffic", contract.RefParams{}, contract.Traffic{}, false},
	{"resources.find", contract.FindParams{}, contract.FindResult{}, false},
	{"resources.delete", contract.DeleteResourcesParams{}, nothing, true},
}

var enums = map[reflect.Type][]string{
	reflect.TypeFor[contract.ResourceType](): {"server", "volume", "network", "subnet", "interface", "gateway", "route_table",
		"firewall", "address", "ssh_key", "access_key", "identity", "policy"},
	reflect.TypeFor[contract.OperationState](): {"running", "done", "failed"},
	reflect.TypeFor[contract.FieldFormat]():    {"text", "multiline", "json", "pem", "url"},
	reflect.TypeFor[contract.GuideMark]():      {"copy", "not"},
	reflect.TypeFor[contract.PublicAddress]():  {"none", "fixed"},
	reflect.TypeFor[contract.Architecture]():   {"x86", "arm"},
	reflect.TypeFor[contract.AccountKind]():    {"standard", "trial", "unknown"},
	reflect.TypeFor[contract.ServerStatus](): {"creating", "starting", "running", "stopping", "stopped", "rebuilding",
		"deleting", "error", "unknown"},
	reflect.TypeFor[protocol.Code](): {"invalid_credentials", "permission_denied", "access_blocked", "quota", "capacity",
		"not_found", "conflict", "rate_limited", "invalid_request", "unavailable", "timeout", "not_supported",
		"newer_bookmark", "unsupported_contract", "internal"},
}

type writer struct {
	out   map[string]string
	order []string
}

func (w *writer) name(t reflect.Type) string {
	switch t {
	case reflect.TypeFor[time.Time]():
		return "string"
	case reflect.TypeFor[json.RawMessage]():
		return "unknown"
	case reflect.TypeFor[module.None]():
		return "Record<string, never>"
	}
	if values, ok := enums[t]; ok {
		return w.declare(clean(t.Name()), func() string {
			return "export type " + clean(t.Name()) + " =\n  | '" + strings.Join(values, "'\n  | '") + "';\n"
		})
	}
	switch t.Kind() {
	case reflect.Pointer:
		return w.name(t.Elem())
	case reflect.Slice:
		return w.name(t.Elem()) + "[]"
	case reflect.Map:
		return "Record<string, " + w.name(t.Elem()) + ">"
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Interface:
		return "unknown"
	case reflect.Struct:
		return w.declare(clean(t.Name()), func() string { return w.object(t) })
	default:
		return "number"
	}
}

// clean avoids names that mean something else in TypeScript.
func clean(name string) string {
	switch name {
	case "Error":
		return "ModuleError"
	case "Code":
		return "ModuleErrorCode"
	case "Result":
		return "StepResult"
	}
	return name
}

func (w *writer) declare(name string, body func() string) string {
	if _, ok := w.out[name]; !ok {
		w.out[name] = ""
		w.out[name] = body()
		w.order = append(w.order, name)
	}
	return name
}

func (w *writer) object(t reflect.Type) string {
	extends, fields := []string{}, ""
	for f := range t.Fields() {
		tag, options, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous {
			extends = append(extends, w.name(f.Type))
			continue
		}
		if tag == "" || tag == "-" {
			continue
		}
		optional := ""
		if strings.Contains(options, "omit") {
			optional = "?"
		}
		fields += fmt.Sprintf("  %s%s: %s;\n", tag, optional, w.name(f.Type))
	}
	head := "export interface " + clean(t.Name())
	if len(extends) > 0 {
		head += " extends " + strings.Join(extends, ", ")
	}
	return head + " {\n" + fields + "}\n"
}

func main() {
	w := &writer{out: map[string]string{}}
	table := "export interface ModuleMethods {\n"
	var stepped []string
	for _, m := range methods {
		table += fmt.Sprintf("  '%s': {\n    params: %s;\n    result: %s;\n  };\n", m.name,
			w.name(reflect.TypeOf(m.params)), w.name(reflect.TypeOf(m.result)))
		if m.stepped {
			stepped = append(stepped, m.name)
		}
	}
	for _, t := range []reflect.Type{reflect.TypeFor[contract.Descriptor](), reflect.TypeFor[protocol.Connection](),
		reflect.TypeFor[protocol.Operation](), reflect.TypeFor[protocol.Error](), reflect.TypeFor[protocol.Hello](), reflect.TypeFor[steps.Result]()} {
		w.name(t)
	}
	slices.Sort(w.order)
	b := &strings.Builder{}
	fmt.Fprintf(b, "// Generated by cmd/contract-ts in flui-infra. Do not edit.\n\nexport const CONTRACT_VERSION = '%s';\n\n", protocol.Version)
	for _, name := range w.order {
		b.WriteString(w.out[name] + "\n")
	}
	b.WriteString(table + "}\n\nexport const STEPPED_METHODS = [\n")
	for _, name := range stepped {
		fmt.Fprintf(b, "  '%s',\n", name)
	}
	b.WriteString("] as const;\n\nexport type ModuleMethod = keyof ModuleMethods;\nexport type SteppedMethod = (typeof STEPPED_METHODS)[number];\nexport type ImmediateMethod = Exclude<ModuleMethod, SteppedMethod>;\n")
	fmt.Fprint(os.Stdout, b.String())
}
