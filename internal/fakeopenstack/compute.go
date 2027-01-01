package fakeopenstack

import (
	"net/http"
	"slices"
	"strings"
	"time"
)

func (c *Cloud) server(t *thing) M {
	changes, _ := t.body["changes"].(int)
	out := M{"id": t.id, "name": t.body["name"], "metadata": t.body["metadata"], "created": t.made.UTC(), "updated": t.made.Add(time.Duration(changes) * time.Second).UTC().Format(time.RFC3339), "flavor": M{"id": t.body["flavorRef"]},
		"OS-EXT-AZ:availability_zone": t.body["zone"], "status": "BUILD", "addresses": M{}}
	if !c.ready(t) || len(t.body["networks"].([]any)) != 1 {
		return out
	}
	if t.body["broken"] == true {
		out["status"], out["fault"] = "ERROR", M{"message": "No valid host was found. There are not enough hosts available."}
		return out
	}
	out["status"] = t.body["status"]
	addresses := M{"Ext-Net": []M{{"addr": "203.0.113.7", "version": 4}, {"addr": "2001:41d0:1::7", "version": 6}}}
	for _, p := range c.things {
		if p.kind == "ports" && p.body["device_id"] == t.id {
			for _, n := range c.things {
				if n.id == p.body["network_id"] {
					addresses[n.body["name"].(string)] = []M{{"addr": "10.0.1.5", "version": 4}}
				}
			}
		}
	}
	out["addresses"] = addresses
	return out
}

func (c *Cloud) compute(base string) {
	c.pages(base+"/servers/detail", "servers", c.server)
	c.one(base+"/servers", "servers", "server", c.server)
	c.write("POST "+base+"/servers", func(r *http.Request, in M) (int, any) {
		s := in["server"].(M)
		region := r.PathValue("region")
		s["zone"] = "nova"
		if strings.HasPrefix(region, "EU-") {
			s["zone"] = strings.ToLower(region) + "-b"
			if z, ok := s["availability_zone"]; ok {
				s["zone"] = z
			}
		}
		s["status"], s["broken"], s["restarts"] = "ACTIVE", c.faults.NoRoom, 0
		t := c.add("servers", region, s["name"].(string), s)
		return 202, M{"server": M{"id": t.id}}
	})
	c.write("DELETE "+base+"/servers/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("servers", r, "id")
		if t == nil {
			return 404, notFound
		}
		c.drop(t)
		c.things = slices.DeleteFunc(c.things, func(p *thing) bool { return p.kind == "ports" && p.body["device_id"] == t.id })
		for _, v := range c.things {
			if v.kind == "volumes" && v.body["server"] == t.id {
				v.body["server"] = nil
			}
		}
		return 204, nil
	})
	c.write("POST "+base+"/servers/{id}/action", func(r *http.Request, in M) (int, any) {
		t := c.find("servers", r, "id")
		if t == nil {
			return 404, notFound
		}
		for name := range in {
			switch name {
			case "os-getConsoleOutput":
				if c.faults.Silent {
					return 500, nil
				}
				text := healthy
				if n := len(c.faults.Console); n > 0 {
					text = c.faults.Console[min(t.body["restarts"].(int), n-1)]
				}
				return 200, M{"output": text}
			case "reboot":
				t.body["restarts"] = t.body["restarts"].(int) + 1
			case "os-start", "unrescue":
				t.body["status"] = "ACTIVE"
			case "os-stop":
				t.body["status"] = "SHUTOFF"
			case "rescue":
				if in["rescue"].(M)["rescue_image_ref"] != "i-debian" {
					return refuse(400, "wrong image")
				}
				t.body["status"] = "RESCUE"
			}
			c.Actions = append(c.Actions, name)
			n, _ := t.body["changes"].(int)
			t.body["changes"] = n + 1
			if name == "rescue" {
				return 200, nil
			}
		}
		return 202, nil
	})
	c.write("POST "+base+"/servers/{id}/remote-consoles", func(r *http.Request, in M) (int, any) {
		if r.Header.Get("OpenStack-API-Version") != "compute 2.6" || in["remote_console"].(M)["type"] != "novnc" {
			return 404, notFound
		}
		return 200, M{"remote_console": M{"protocol": "vnc", "type": "novnc", "url": "https://console.example/1"}}
	})
	c.keypairs(base)
	c.read(base+"/servers/{id}/os-interface", func(r *http.Request) (int, any) {
		out := []M{}
		for _, p := range c.all("ports", r.PathValue("region")) {
			if p.body["device_id"] == r.PathValue("id") {
				out = append(out, M{"port_id": p.id, "net_id": p.body["network_id"]})
			}
		}
		return 200, M{"interfaceAttachments": out}
	})
	c.write("POST "+base+"/servers/{id}/os-interface", func(r *http.Request, in M) (int, any) {
		t := c.find("servers", r, "id")
		if t == nil {
			return 404, notFound
		}
		if !c.ready(t) {
			return refuse(409, "Cannot 'attach_interface' while it is in vm_state building")
		}
		p := c.add("ports", t.region, "", M{"device_id": t.id, "device_owner": "compute:nova", "network_id": in["interfaceAttachment"].(M)["net_id"]})
		return 200, M{"interfaceAttachment": M{"port_id": p.id}}
	})
	c.write("DELETE "+base+"/servers/{id}/os-interface/{port}", func(r *http.Request, _ M) (int, any) {
		if p := c.find("ports", r, "port"); p != nil {
			c.drop(p)
			return 202, nil
		}
		return 404, notFound
	})
	c.read(base+"/servers/{id}/os-volume_attachments", func(r *http.Request) (int, any) {
		out := []M{}
		for _, v := range c.all("volumes", r.PathValue("region")) {
			if v.body["server"] == r.PathValue("id") {
				out = append(out, M{"id": v.id, "volumeId": v.id, "serverId": v.body["server"], "device": "/dev/sdb"})
			}
		}
		return 200, M{"volumeAttachments": out}
	})
	c.write("POST "+base+"/servers/{id}/os-volume_attachments", func(r *http.Request, in M) (int, any) {
		id, server := in["volumeAttachment"].(M)["volumeId"], c.find("servers", r, "id")
		for _, v := range c.all("volumes", r.PathValue("region")) {
			if v.id != id || server == nil {
				continue
			}
			if v.body["server"] != nil || !c.ready(v) {
				return refuse(400, "volume is not available")
			}
			if zone, ok := v.body["availability_zone"]; server.body["zone"] != "nova" && (!ok || zone != server.body["zone"]) {
				return refuse(400, "server and volume are not in the same availability_zone")
			}
			v.body["server"] = server.id
			return 200, M{"volumeAttachment": M{"id": v.id}}
		}
		return 404, notFound
	})
	c.write("DELETE "+base+"/servers/{id}/os-volume_attachments/{volume}", func(r *http.Request, _ M) (int, any) {
		if v := c.find("volumes", r, "volume"); v != nil {
			v.body["server"] = nil
			return 202, nil
		}
		return 404, notFound
	})
}

func (c *Cloud) keypairs(base string) {
	c.pages(base+"/os-keypairs", "keypairs", func(t *thing) M { return M{"keypair": t.body} })
	c.write("POST "+base+"/os-keypairs", func(r *http.Request, in M) (int, any) {
		k := in["keypair"].(M)
		for _, t := range c.all("keypairs", r.PathValue("region")) {
			if t.body["name"] == k["name"] {
				return refuse(409, "Key pair already exists")
			}
		}
		c.things = append(c.things, &thing{kind: "keypairs", region: r.PathValue("region"), id: k["name"].(string), body: k})
		return 201, M{"keypair": k}
	})
	c.write("DELETE "+base+"/os-keypairs/{id}", func(r *http.Request, _ M) (int, any) {
		if t := c.find("keypairs", r, "id"); t != nil {
			c.drop(t)
			return 204, nil
		}
		return 404, notFound
	})
}
