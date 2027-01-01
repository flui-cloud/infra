package fakeazure

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

func (c *Cloud) about(w http.ResponseWriter) {
	state, quota := "Enabled", "PayAsYouGo_2014-09-01"
	if c.faults.Trial {
		quota = "FreeTrial_2014-09-01"
	}
	if c.faults.Off {
		state = "Disabled"
	}
	answer(w, 200, M{"id": "/subscriptions/" + Subscription, "subscriptionId": Subscription, "displayName": "flui-test", "state": state, "subscriptionPolicies": M{"quotaId": quota}})
}

func locations() []M {
	one := func(name, title, kind string, zones ...string) M {
		out := M{"name": name, "displayName": title, "metadata": M{"regionType": kind}}
		all := []M{}
		for _, z := range zones {
			all = append(all, M{"logicalZone": z, "physicalZone": name + "-az" + z})
		}
		if len(all) > 0 {
			out["availabilityZoneMappings"] = all
		}
		return out
	}
	return []M{one(Second, "West Europe", "Physical", "3", "1", "2"), one(Region, "Italy North", "Physical", "1", "2", "3"), one("ukwest", "UK West", "Physical"), one("europe", "Europe", "Logical"), one("eastus2euap", "East US 2 EUAP", "Physical"), one("eastusstg", "East US STG", "Physical")}
}

// machine is a size there is, and where.
type machine struct {
	name, vcpu, memory, arch, controllers, disks string
	// not are the zones that do not have it, and kept says who may not.
	not  []string
	kept bool
}

var machines = []machine{
	{"Standard_B2s", "2", "4", "x64", "", "4", nil, false},
	{"Standard_B2pls_v2", "2", "4", "Arm64", "SCSI", "8", nil, false},
	{"Standard_D2as_v5", "2", "8", "x64", "SCSI, NVMe", "4", []string{"3"}, false},
	{"Standard_D2ads_v5", "2", "8", "x64", "SCSI", "4", nil, false},
	{"Standard_D2s_v7", "2", "8", "x64", "NVMe", "4", nil, false},
	{"Standard_E2as_v5", "2", "16", "x64", "SCSI", "4", nil, true},
	{"Standard_NC4as_T4_v3", "4", "28", "x64", "SCSI", "8", nil, false},
}

func skus(region string) []M {
	out := []M{{"resourceType": "disks", "name": "StandardSSD_LRS", "locations": []string{region}}}
	for _, m := range machines {
		can := []M{{"name": "vCPUs", "value": m.vcpu}, {"name": "MemoryGB", "value": m.memory}, {"name": "CpuArchitectureType", "value": m.arch}, {"name": "HyperVGenerations", "value": "V1,V2"}, {"name": "MaxDataDiskCount", "value": m.disks}}
		if m.controllers != "" {
			can = append(can, M{"name": "DiskControllerTypes", "value": m.controllers})
		}
		zones, limits := []string{"2", "1", "3"}, []M{}
		if region == "ukwest" {
			zones = nil
		}
		if len(m.not) > 0 {
			limits = append(limits, M{"type": "Zone", "reasonCode": "NotAvailableForSubscription", "restrictionInfo": M{"locations": []string{region}, "zones": m.not}})
		}
		if m.kept {
			limits = append(limits, M{"type": "Location", "reasonCode": "NotAvailableForSubscription", "restrictionInfo": M{"locations": []string{region}}})
		}
		out = append(out, M{"resourceType": "virtualMachines", "name": m.name, "family": "Family of " + m.name, "locations": []string{region}, "capabilities": can, "locationInfo": []M{{"location": region, "zones": zones}}, "restrictions": limits})
	}
	return out
}

// usages are the limits of the subscription. Azure does not write a kind the
// same way everywhere.
func (c *Cloud) usages() []M {
	out := []M{}
	for name, most := range c.faults.May {
		if name != "cores" {
			name = "family of " + name
		}
		out = append(out, M{"unit": "Count", "currentValue": 0, "limit": most, "name": M{"value": name, "localizedValue": name}})
	}
	return out
}

func offered(name, zone string) bool {
	return slices.ContainsFunc(machines, func(m machine) bool { return m.name == name && !m.kept && !slices.Contains(m.not, zone) })
}

// prices is the public list, which wants no token.
func (c *Cloud) prices(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	off := c.faults.NoPrices
	busy := c.faults.PricesBusy > 0
	c.faults.PricesBusy--
	c.mu.Unlock()
	if busy {
		w.Header().Set("Retry-After", "1")
		answer(w, 429, M{})
		return
	}
	q := r.URL.Query()
	filter := q.Get("$filter")
	if off || r.Header.Get("Authorization") != "" || q.Get("currencyCode") != "'EUR'" {
		answer(w, 400, M{})
		return
	}
	all := []M{}
	line := func(price float64, from int, meter, product, unit, machine, sku string) {
		all = append(all, M{"currencyCode": "EUR", "retailPrice": price, "tierMinimumUnits": from, "meterName": meter, "productName": product, "unitOfMeasure": unit, "armSkuName": machine, "skuName": sku, "type": "Consumption"})
	}
	if strings.Contains(filter, "Virtual Machines") {
		line(0.051046, 0, "B2s", "Virtual Machines BS Series Windows", "1 Hour", "Standard_B2s", "B2s")
		line(0.043754, 0, "B2s", "Virtual Machines BS Series", "1 Hour", "Standard_B2s", "B2s")
		line(0.004, 0, "B2s Spot", "Virtual Machines BS Series", "1 Hour", "Standard_B2s", "B2s Spot")
		line(0.05, 0, "B2pls v2", "Bpsv2 Series Cloud Services", "1 Hour", "Standard_B2pls_v2", "B2pls v2")
		line(0.031, 0, "B2pls v2", "Virtual Machines Bpsv2 Series", "1 Hour", "Standard_B2pls_v2", "B2pls v2")
		line(0.09, 0, "D2as v5", "Virtual Machines Dasv5 Series", "1 Hour", "Standard_D2as_v5", "D2as v5")
		line(0.08, 0, "D2as v5", "Virtual Machines Dasv5 Series", "1 Hour", "Standard_D2as_v5", "D2as v5")
	} else {
		line(8.750741, 0, "E10 LRS Disk", "Standard SSD Managed Disks", "1/Month", "", "E10 LRS")
		line(0.004558, 0, "Standard IPv4 Static Public IP", "IP Addresses", "1 Hour", "", "Standard")
		line(0, 0, "Standard Data Transfer Out", "Rtn Preference: MGN", "1 GB", "", "Standard")
		line(0.045577, 153695, "Standard Data Transfer Out", "Rtn Preference: MGN", "1 GB", "", "Standard")
		line(0.079304, 100, "Standard Data Transfer Out", "Rtn Preference: MGN", "1 GB", "", "Standard")
		line(0.072923, 100, "Standard Data Transfer Out", "Bandwidth - Routing Preference: Internet", "1 GB", "", "Standard")
	}
	from, _ := strconv.Atoi(q.Get("$skip"))
	to := min(from+page, len(all))
	out := M{"Items": all[min(from, len(all)):to], "NextPageLink": nil}
	if to < len(all) {
		q.Set("$skip", strconv.Itoa(to))
		out["NextPageLink"] = (&url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawQuery: q.Encode()}).String()
	}
	answer(w, 200, out)
}
