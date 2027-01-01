package fakeopenstack

import (
	"net/http"
	"slices"
)

func (c *Cloud) disk(t *thing) M {
	out := M{"id": t.id, "name": t.body["name"], "size": t.body["size"], "metadata": t.body["metadata"], "status": "creating", "attachments": []M{},
		"availability_zone": t.body["availability_zone"], "created_at": t.made.UTC().Format("2006-01-02T15:04:05.000000")}
	if c.ready(t) {
		out["status"] = "available"
		if s := t.body["server"]; s != nil {
			out["status"], out["attachments"] = "in-use", []M{{"server_id": s, "device": "/dev/vdb"}}
		}
	}
	return out
}

// blockStorage is the volumes, and how the compute service puts them on a
// server.
func (c *Cloud) blockStorage(compute, base string) {
	c.onServers(compute)
	if c.generic.Storage == "none" {
		return
	}
	c.read(base+"/limits", func(r *http.Request) (int, any) {
		count, size := 0, 0
		for _, v := range c.all("volumes", r.PathValue("region")) {
			n, _ := v.body["size"].(float64)
			count, size = count+1, size+int(n)
		}
		return 200, M{"limits": M{"rate": []any{}, "absolute": M{"maxTotalVolumes": 10, "totalVolumesUsed": count, "maxTotalVolumeGigabytes": 1000, "totalGigabytesUsed": size}}}
	})
	c.read(base+"/os-availability-zone", func(*http.Request) (int, any) {
		out := []M{}
		for _, z := range c.generic.Zones {
			out = append(out, M{"zoneName": z, "zoneState": M{"available": true}})
		}
		return 200, M{"availabilityZoneInfo": out}
	})
	c.pages(base+"/volumes/detail", "volumes", c.disk)
	c.one(base+"/volumes", "volumes", "volume", c.disk)
	c.write("POST "+base+"/volumes", func(r *http.Request, in M) (int, any) {
		v := in["volume"].(M)
		if zone, sent := v["availability_zone"].(string); sent && !slices.Contains(c.generic.Zones, zone) {
			return refuse(400, "Availability zone '"+zone+"' is invalid.")
		} else if !sent {
			v["availability_zone"] = c.generic.Zones[0]
		}
		if ref := v["imageRef"]; ref != nil {
			least, _ := pick(c.generic.Images, ref)["min_disk"].(int)
			if size, _ := v["size"].(float64); int(size) < least {
				return refuse(400, "Invalid input received: Volume size cannot be smaller than the image minDisk size.")
			}
		}
		return 202, M{"volume": c.disk(c.add("volumes", r.PathValue("region"), v["name"].(string), v))}
	})
	c.write("POST "+base+"/volumes/{id}/action", func(r *http.Request, in M) (int, any) {
		t := c.find("volumes", r, "id")
		if t == nil {
			return 404, notFound
		}
		asks := r.Header.Get("OpenStack-API-Version") == "volume 3.42"
		if asks && c.generic.Offline {
			return 406, M{"computeFault": M{"code": 406, "message": "Version 3.42 is not supported by the API. Minimum is 3.0 and maximum is 3.27."}}
		}
		if t.body["server"] != nil && !asks {
			return refuse(400, "Invalid volume: Volume status must be 'available' to extend.")
		}
		t.body["size"] = in["os-extend"].(M)["new_size"]
		return 202, nil
	})
	c.write("DELETE "+base+"/volumes/{id}", func(r *http.Request, _ M) (int, any) {
		t := c.find("volumes", r, "id")
		if t == nil {
			return 404, notFound
		}
		if t.body["server"] != nil || !c.ready(t) {
			return refuse(400, "Invalid volume: Volume status must be available or error.")
		}
		c.drop(t)
		return 202, nil
	})
}

func (c *Cloud) onServers(base string) {
	c.read(base+"/servers/{id}/os-volume_attachments", func(r *http.Request) (int, any) {
		out := []M{}
		for _, v := range c.all("volumes", r.PathValue("region")) {
			if v.body["server"] == r.PathValue("id") {
				out = append(out, M{"id": v.id, "volumeId": v.id, "serverId": v.body["server"], "device": "/dev/vdb"})
			}
		}
		return 200, M{"volumeAttachments": out}
	})
	c.write("POST "+base+"/servers/{id}/os-volume_attachments", func(r *http.Request, in M) (int, any) {
		v, server := c.byID("volumes", in["volumeAttachment"].(M)["volumeId"]), c.find("servers", r, "id")
		switch {
		case v == nil || server == nil:
			return 404, notFound
		case v.body["server"] != nil || !c.ready(v):
			return refuse(400, "Invalid volume: volume status must be 'available'.")
		}
		v.body["server"] = server.id
		return 200, M{"volumeAttachment": M{"id": v.id}}
	})
	c.write("DELETE "+base+"/servers/{id}/os-volume_attachments/{volume}", func(r *http.Request, _ M) (int, any) {
		v := c.find("volumes", r, "volume")
		switch {
		case v == nil:
			return 404, notFound
		case v.body["root"] == true:
			return refuse(403, "Cannot detach a root device volume")
		}
		v.body["server"] = nil
		return 202, nil
	})
}
