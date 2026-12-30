package fakeazure

import (
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
	"time"
)

var images = []string{"ubuntu-24_04-lts/server", "ubuntu-24_04-lts/server-arm64", "0001-com-ubuntu-server-jammy/22_04-lts-gen2", "0001-com-ubuntu-server-jammy/22_04-lts-arm64"}

func view(state, power, message string) M {
	return M{"statuses": []any{M{"code": "ProvisioningState/" + state, "message": message, "time": time.Now().UTC().Format(time.RFC3339Nano)}, M{"code": "PowerState/" + power}}}
}

func zoneOf(f M) string {
	if all := list(f["zones"]); len(all) > 0 {
		return text(all[0])
	}
	return ""
}

// ordered refuses a server that cannot be, before anything of it is made.
func ordered(body M) *Failure {
	p := fields(body["properties"])
	store, system := fields(p["storageProfile"]), fields(p["osProfile"])
	size, from, zone := text(fields(p["hardwareProfile"])["vmSize"]), fields(store["imageReference"]), zoneOf(body)
	script, err := base64.StdEncoding.DecodeString(text(system["customData"]))
	at := slices.IndexFunc(machines, func(m machine) bool { return m.name == size })
	switch {
	case at < 0:
		return invalid("InvalidParameter", "The value "+size+" provided for the VM size is not valid.")
	case !offered(size, zone):
		return &Failure{409, "SkuNotAvailable", "The requested VM size for resource 'Following SKUs have failed for Capacity Restrictions: " + size + "' is currently not available in location."}
	case text(from["publisher"]) != "Canonical" || !slices.Contains(images, text(from["offer"])+"/"+text(from["sku"])):
		return &Failure{404, "PlatformImageNotFound", "The platform image is not available. Verify that all fields in the storage profile are correct."}
	case (machines[at].arch == "Arm64") != strings.HasSuffix(text(from["sku"]), "arm64"):
		return invalid("BadRequest", "Cannot create a VM of size '"+size+"' because this VM size only supports a CPU Architecture of '"+machines[at].arch+"'.")
	case text(store["diskControllerType"]) != "SCSI" || machines[at].controllers != "" && !strings.Contains(machines[at].controllers, "SCSI"):
		return invalid("InvalidParameter", "The disk controller type is not supported by the VM size.")
	case number(fields(store["osDisk"])["diskSizeGB"]) < 30:
		return invalid("InvalidParameter", "The specified disk size is smaller than the size of the corresponding disk in the VM image: 30 GB.")
	case err != nil || len(script) > 65535:
		return invalid("InvalidParameter", "Custom data in OSProfile must be in Base64 encoding and with a maximum length of 87380 characters.")
	case len(list(fields(fields(system["linuxConfiguration"])["ssh"])["publicKeys"])) == 0 || text(system["computerName"]) == "" || len(text(system["computerName"])) > 64:
		return invalid("InvalidParameter", "Authentication using either SSH or by user name and password must be enabled in Linux profile.")
	}
	if limit, _ := strconv.Atoi(machines[at].disks); len(list(store["dataDisks"])) > limit {
		return &Failure{409, "OperationNotAllowed", "The maximum number of data disks allowed to be attached to a VM of this size is " + machines[at].disks + "."}
	}
	return nil
}

func (c *Cloud) start(name string, _ *thing, body M) *Failure {
	if failure := ordered(body); failure != nil {
		return failure
	}
	p, region := fields(body["properties"]), body["location"]
	attached, faces := []*thing{}, list(fields(p["networkProfile"])["networkInterfaces"])
	luns := map[int]bool{}
	for _, one := range list(fields(p["storageProfile"])["dataDisks"]) {
		d, failure := c.ready(disks, fields(one)["managedDisk"], region)
		switch lun := number(fields(one)["lun"]); {
		case failure != nil:
			return failure
		case zoneOf(d.f) != zoneOf(body):
			return invalid("BadRequest", "Disk "+d.name+" cannot be attached to the VM because it is not in the same zone as the VM.")
		case text(d.f["managedBy"]) != "":
			return &Failure{409, "ConflictingUserInput", "Disk '" + d.name + "' cannot be attached as the disk is already owned by VM."}
		case luns[lun]:
			return invalid("InvalidParameter", "The value of parameter dataDisk.lun is invalid.")
		default:
			luns[lun], attached = true, append(attached, d)
		}
	}
	if len(faces) != 1 {
		return invalid("InvalidParameter", "A VM needs a network interface.")
	}
	card, failure := c.ready(cards, faces[0], region)
	if failure != nil {
		return failure
	}
	if card.p()["virtualMachine"] != nil {
		return invalid("NicInUse", "Network Interface is used by existing resource.")
	}
	t := c.keep(servers, name, nil, body)
	card.p()["virtualMachine"] = M{"id": t.f["id"]}
	for _, d := range attached {
		d.f["managedBy"] = t.f["id"]
	}
	c.next++
	first := name + "_OsDisk_1_" + strconv.Itoa(c.next)
	c.add(disks, first, M{"location": region, "managedBy": t.f["id"], "properties": M{"osType": "Linux", "provisioningState": "Succeeded", "diskSizeGB": fields(fields(p["storageProfile"])["osDisk"])["diskSizeGB"]}})
	fields(fields(p["storageProfile"])["osDisk"])["name"] = first
	p["timeCreated"] = time.Now().UTC().Format(time.RFC3339Nano)
	p["instanceView"] = view("creating", "starting", "")
	t.turn("Creating", c.outcome(t, "running", "stopped"))
	return nil
}

// outcome is how a start ends, which Azure may know only later.
func (c *Cloud) outcome(t *thing, good, bad string) func() {
	if len(c.faults.Late) == 0 {
		return func() { t.p()["instanceView"] = view("succeeded", good, "") }
	}
	f := c.faults.Late[0]
	c.faults.Late = c.faults.Late[1:]
	return func() {
		t.p()["provisioningState"] = "Failed"
		t.p()["instanceView"] = view("failed/"+f.Code, bad, f.Message)
	}
}

// away takes a server away, with what goes with it when it was asked to.
func (c *Cloud) away(t *thing, parts bool) {
	for _, o := range slices.Clone(c.things) {
		switch {
		case o.kind == disks && strings.EqualFold(text(o.f["managedBy"]), text(t.f["id"])):
			if delete(o.f, "managedBy"); o.p()["osType"] != nil {
				c.drop(o)
			}
		case o.kind == cards && strings.EqualFold(text(fields(o.p()["virtualMachine"])["id"]), text(t.f["id"])):
			delete(o.p(), "virtualMachine")
			face := fields(list(fields(t.p()["networkProfile"])["networkInterfaces"])[0])
			if parts && fields(face["properties"])["deleteOption"] == "Delete" {
				c.unplugged(o)
				c.drop(o)
			}
		}
	}
	c.drop(t)
}

// deaf counts what is asked of a system that is still coming up: the real one
// can miss it, and then Azure takes ten minutes.
func (c *Cloud) deaf(t *thing) {
	view := fields(t.p()["instanceView"])
	up := false
	for _, s := range list(view["statuses"]) {
		up = up || fields(s)["code"] == "PowerState/running"
	}
	for _, s := range list(view["statuses"]) {
		at, err := time.Parse(time.RFC3339Nano, text(fields(s)["time"]))
		if up && err == nil && time.Since(at) < c.faults.Boots {
			c.Missed++
		}
	}
}

func (c *Cloud) act(t *thing, what string, body M) (int, any, *Failure) {
	set := func(power string) func() { return func() { t.p()["instanceView"] = view("succeeded", power, "") } }
	switch strings.ToLower(what) {
	case "start":
		set("starting")()
		t.turn("Updating", c.outcome(t, "running", "deallocated"))
	case "deallocate":
		c.deaf(t)
		set("deallocating")()
		t.turn("Updating", set("deallocated"))
	case "restart":
		c.deaf(t)
		t.turn("Updating", set("running"))
	case "attachdetachdatadisks":
		store := fields(t.p()["storageProfile"])
		for _, one := range list(body["dataDisksToDetach"]) {
			id := text(fields(one)["diskId"])
			d := c.linked(disks, M{"id": id})
			if d == nil || !strings.EqualFold(text(d.f["managedBy"]), text(t.f["id"])) {
				return 0, nil, invalid("InvalidParameter", "The disk is not attached to this VM.")
			}
			t.turn("Updating", func() {
				delete(d.f, "managedBy")
				store["dataDisks"] = slices.DeleteFunc(slices.Clone(list(store["dataDisks"])), func(o any) bool {
					return strings.EqualFold(text(fields(fields(o)["managedDisk"])["id"]), id)
				})
			})
		}
		return 202, store, nil
	default:
		return 0, nil, &Failure{404, "NotFound", "No such action."}
	}
	return 202, nil, nil
}
