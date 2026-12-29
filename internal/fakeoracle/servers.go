package fakeoracle

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

func (c *Cloud) free() string {
	c.next++
	return fmt.Sprintf("203.0.%d.%d", 113+c.next/250%100, c.next%250+1)
}

// put puts a public address on a private one, or takes it off.
func (c *Cloud) put(at, inner *thing) {
	was := c.get("privateip", text(at.f["privateIpId"]))
	show := func(on *thing, ip any) {
		if on == nil {
			return
		}
		if card := c.get("vnic", text(on.f["vnicId"])); card != nil {
			card.f["publicIp"] = ip
		}
	}
	show(was, nil)
	if inner == nil {
		delete(at.f, "privateIpId")
		at.turn("UNASSIGNING", "AVAILABLE", nil)
		return
	}
	at.f["privateIpId"], at.f["assignedEntityId"] = inner.id, inner.id
	at.turn("ASSIGNING", "ASSIGNED", func() { show(inner, at.f["ipAddress"]) })
}

func (c *Cloud) target(id any) (*thing, *Failure) {
	inner := c.get("privateip", text(id))
	if inner == nil {
		return nil, hidden()
	}
	if on := c.where("publicip", "privateIpId", inner.id); len(on) > 0 {
		return nil, &Failure{409, "Conflict", "The private IP " + inner.id + " already has a public IP."}
	}
	return inner, nil
}

func (c *Cloud) addresses() {
	c.mux.HandleFunc("POST "+base+"publicIps/actions/getByPrivateIpId", func(w http.ResponseWriter, r *http.Request) {
		body := M{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		defer c.mu.Unlock()
		if on := c.where("publicip", "privateIpId", body["privateIpId"]); len(on) > 0 {
			answer(w, 200, on[0].f)
			return
		}
		fail(w, *hidden())
	})
	c.change("POST publicIps", "create address", func(region string, _ *http.Request, body M) (*thing, *Failure) {
		if body["compartmentId"] != Tenancy {
			return nil, hidden()
		}
		var inner *thing
		if id := body["privateIpId"]; id != nil || body["lifetime"] == "EPHEMERAL" {
			var refused *Failure
			if inner, refused = c.target(id); refused != nil {
				return nil, refused
			}
		}
		return c.address(region, body, inner), nil
	})
	c.change("PUT publicIps/{id}", "change address", c.of("publicip", func(t *thing, _ *http.Request, body M) *Failure {
		if t.then != "" {
			return busy(t)
		}
		if tags := body["freeformTags"]; tags != nil {
			t.f["freeformTags"] = tags
		}
		switch id := body["privateIpId"]; {
		case id == nil:
		case t.f["lifetime"] != "RESERVED":
			return invalid("An ephemeral public IP cannot be moved")
		case id == "":
			c.put(t, nil)
		default:
			inner, refused := c.target(id)
			if refused != nil {
				return refused
			}
			c.put(t, inner)
		}
		return nil
	}))
	c.change("DELETE publicIps/{id}", "delete address", c.ending("publicip", func(t *thing) *Failure {
		if t.f["privateIpId"] != nil {
			c.put(t, nil)
		}
		return nil
	}, nil))
}

func (c *Cloud) address(region string, body M, inner *thing) *thing {
	f := maps.Clone(body)
	delete(f, "privateIpId")
	f["ipAddress"], f["scope"] = c.free(), "REGION"
	if f["lifetime"] == "EPHEMERAL" {
		f["scope"] = "AVAILABILITY_DOMAIN"
	}
	t := c.add("publicip", region, "AVAILABLE", f)
	if inner != nil {
		c.put(t, inner)
	}
	return t
}

func (c *Cloud) volumes() {
	c.change("POST volumes", "create volume", func(region string, _ *http.Request, body M) (*thing, *Failure) {
		if body["compartmentId"] != Tenancy {
			return nil, hidden()
		}
		if !slices.Contains(zoneNames(region), text(body["availabilityDomain"])) || number(body["sizeInGBs"]) < 50 {
			return nil, invalid("The volume cannot be made like that")
		}
		t := c.add("volume", region, "", maps.Clone(body))
		t.turn("PROVISIONING", "AVAILABLE", nil)
		return t, nil
	})
	c.change("PUT volumes/{id}", "change volume", c.of("volume", func(t *thing, _ *http.Request, body M) *Failure {
		if t.state() != "AVAILABLE" {
			return busy(t)
		}
		if number(body["sizeInGBs"]) <= number(t.f["sizeInGBs"]) {
			return invalid("A volume only grows")
		}
		t.f["sizeInGBs"] = body["sizeInGBs"]
		t.turn("PROVISIONING", "AVAILABLE", nil)
		return nil
	}))
	c.change("DELETE volumes/{id}", "delete volume", c.ending("volume", func(t *thing) *Failure {
		if on := c.where("volumeattachment", "volumeId", t.id); len(on) > 0 {
			return used(t, "volume attachment")
		}
		return nil
	}, nil))
	c.change("POST volumeAttachments", "attach volume", func(region string, _ *http.Request, body M) (*thing, *Failure) {
		v, i := c.get("volume", text(body["volumeId"])), c.get("instance", text(body["instanceId"]))
		if v == nil || i == nil {
			return nil, hidden()
		}
		if v.state() != "AVAILABLE" || i.state() != "RUNNING" || len(c.where("volumeattachment", "volumeId", v.id)) > 0 {
			return nil, busy(v)
		}
		if v.f["availabilityDomain"] != i.f["availabilityDomain"] || body["type"] != "paravirtualized" {
			return nil, invalid("The volume cannot go on this server")
		}
		for _, o := range c.where("volumeattachment", "instanceId", i.id) {
			if o.f["device"] == body["device"] {
				return nil, invalid("The device is taken")
			}
		}
		f := maps.Clone(body)
		delete(f, "type")
		f["attachmentType"], f["availabilityDomain"] = "paravirtualized", v.f["availabilityDomain"]
		t := c.add("volumeattachment", region, "", f)
		t.turn("ATTACHING", "ATTACHED", nil)
		return t, nil
	})
	c.change("DELETE volumeAttachments/{id}", "detach volume", func(region string, r *http.Request, body M) (*thing, *Failure) {
		_, refused := c.of("volumeattachment", func(t *thing, _ *http.Request, _ M) *Failure {
			if t.state() != "ATTACHED" {
				return busy(t)
			}
			t.turn("DETACHING", "DETACHED", nil)
			return nil
		})(region, r, body)
		return nil, refused
	})
}

// order checks what a new server asks for.
func (c *Cloud) order(region string, body M) *Failure {
	zone, config, card := text(body["availabilityDomain"]), fields(body["shapeConfig"]), fields(body["createVnicDetails"])
	subnet := c.get("subnet", text(card["subnetId"]))
	if body["compartmentId"] != Tenancy || subnet == nil || !slices.Contains(zoneNames(region), zone) || !offered(zone, text(body["shape"])) {
		return hidden()
	}
	if subnet.state() != "AVAILABLE" {
		return busy(subnet)
	}
	if number(config["ocpus"]) < 1 || number(config["memoryInGBs"]) < number(config["ocpus"]) {
		return invalid("The shape configuration is not valid")
	}
	source := fields(body["sourceDetails"])
	if source["sourceType"] != "image" || !strings.HasPrefix(text(source["imageId"]), "ocid1.image.oc1."+region) || number(source["bootVolumeSizeInGBs"]) < 50 {
		return invalid("The image is not valid")
	}
	if strings.Contains(text(source["imageId"]), "aarch64") != strings.Contains(text(body["shape"]), ".A1.") {
		return invalid("The image does not go with the shape")
	}
	size := 0
	for k, v := range fields(body["metadata"]) {
		size += len(k) + len(text(v))
	}
	if size > 32000 {
		return invalid("The metadata is too long")
	}
	if refused := c.fitting(subnet.id, list(card["nsgIds"])); refused != nil {
		return refused
	}
	if slices.Contains(c.faults.Full, zone[len(zone)-1:]) {
		return &Failure{500, "InternalError", "Out of host capacity."}
	}
	return nil
}

func (c *Cloud) launch(region string, _ *http.Request, body M) (*thing, *Failure) {
	if refused := c.order(region, body); refused != nil {
		return nil, refused
	}
	f, card := maps.Clone(body), fields(body["createVnicDetails"])
	delete(f, "createVnicDetails")
	i := c.add("instance", region, "", f)
	if c.faults.TakenBack > 0 {
		c.faults.TakenBack--
		i.turn("PROVISIONING", "TERMINATED", nil)
		return i, nil
	}
	i.turn("PROVISIONING", "RUNNING", nil)
	c.next++
	ip := fmt.Sprintf("10.9.%d.%d", c.next/250%250, c.next%250+2)
	v := c.add("vnic", region, "AVAILABLE", M{"subnetId": card["subnetId"], "nsgIds": card["nsgIds"], "privateIp": ip, "isPrimary": true})
	inner := c.add("privateip", region, "", M{"vnicId": v.id, "ipAddress": ip, "isPrimary": true})
	plug := c.add("vnicattachment", region, "", M{"instanceId": i.id, "vnicId": v.id, "subnetId": card["subnetId"]})
	plug.turn("ATTACHING", "ATTACHED", nil)
	if card["assignPublicIp"] == true {
		c.address(region, M{"lifetime": "EPHEMERAL"}, inner)
	}
	return i, nil
}

// away takes with a server what was only its own.
func (c *Cloud) away(i *thing) {
	for _, plug := range c.where("vnicattachment", "instanceId", i.id) {
		for _, inner := range c.where("privateip", "vnicId", plug.f["vnicId"]) {
			for _, at := range c.where("publicip", "privateIpId", inner.id) {
				if at.f["lifetime"] == "EPHEMERAL" {
					c.forget(at)
					continue
				}
				c.put(at, nil)
			}
			c.forget(inner)
		}
		c.forget(c.get("vnic", text(plug.f["vnicId"])))
		plug.f["lifecycleState"] = "DETACHED"
	}
	for _, j := range c.where("volumeattachment", "instanceId", i.id) {
		j.f["lifecycleState"], j.then = "DETACHED", ""
	}
}

func (c *Cloud) servers() {
	c.change("POST instances", "create server", c.launch)
	c.change("DELETE instances/{id}", "delete server", func(region string, r *http.Request, body M) (*thing, *Failure) {
		_, refused := c.of("instance", func(t *thing, r *http.Request, _ M) *Failure {
			if r.URL.Query().Get("preserveBootVolume") != "false" {
				return invalid("The first disk would stay")
			}
			t.turn("TERMINATING", "TERMINATED", func() { c.away(t) })
			return nil
		})(region, r, body)
		return nil, refused
	})
	c.change("POST instances/{id}", "power", c.of("instance", func(t *thing, r *http.Request, _ M) *Failure {
		action := r.URL.Query().Get("action")
		needs := "RUNNING"
		if action == "START" {
			needs = "STOPPED"
		}
		if t.state() != needs {
			return busy(t)
		}
		switch action {
		case "START", "SOFTRESET":
			t.turn("STARTING", "RUNNING", nil)
		case "SOFTSTOP":
			t.turn("STOPPING", "STOPPED", nil)
		default:
			return invalid("Unknown action")
		}
		return nil
	}))
}
