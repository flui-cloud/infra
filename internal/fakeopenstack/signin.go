package fakeopenstack

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type asked struct {
	Auth struct {
		Identity struct {
			Methods     []string
			Application struct {
				ID, Name, Secret string
				User             struct{ ID, Name string }
			} `json:"application_credential"`
			Password struct {
				User struct{ ID, Name, Password string }
			}
		}
		Scope *struct{ Project struct{ ID, Name string } }
	}
}

// entrance is the identity service, under a path of its own as most clouds have
// it.
func (c *Cloud) entrance() {
	const at = "/identity/v3"
	projects := []M{{"id": Project, "name": "flui tests", "enabled": true}}
	for i, name := range c.generic.Projects {
		projects = append(projects, M{"id": fmt.Sprintf("project-%d", i), "name": name, "enabled": true})
	}
	c.mux.HandleFunc("POST "+at+"/auth/tokens", c.enter)
	c.mux.HandleFunc("GET "+at+"/auth/projects", c.guard(func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, M{"projects": projects}) }))
	c.mux.HandleFunc("GET "+at+"/users/u-1/application_credentials/"+AppID, c.guard(func(w http.ResponseWriter, _ *http.Request) {
		out := M{"id": AppID, "name": "flui", "unrestricted": false, "expires_at": nil}
		if c.generic.Ends != nil {
			out["expires_at"] = c.generic.Ends.UTC().Format("2006-01-02T15:04:05.000000")
		}
		answer(w, 200, M{"application_credential": out})
	}))
}

// admits says whether a sign-in is a good one, and whether it names a project.
func (c *Cloud) admits(in asked) (bool, bool) {
	id := in.Auth.Identity
	if c.generic.Expired || len(id.Methods) != 1 {
		return false, false
	}
	if id.Methods[0] == "application_credential" {
		a := id.Application
		known := a.ID == AppID || a.Name == "flui" && (a.User.ID == "u-1" || a.User.Name == Username)
		return known && a.Secret == AppSecret && in.Auth.Scope == nil, true
	}
	u, scope := id.Password.User, in.Auth.Scope
	good := (u.ID == "u-1" || u.Name == Username) && u.Password == Password
	return good && (scope == nil || scope.Project.ID == Project || scope.Project.Name == "flui tests"), scope != nil
}

func (c *Cloud) enter(w http.ResponseWriter, r *http.Request) {
	var in asked
	_ = json.NewDecoder(r.Body).Decode(&in)
	good, scoped := c.admits(in)
	if !good {
		answer(w, 401, M{"error": M{"code": 401, "title": "Unauthorized", "message": "The request you have made requires authentication."}})
		return
	}
	c.mu.Lock()
	w.Header().Set("X-Subject-Token", fmt.Sprintf("token-%d", c.token))
	c.mu.Unlock()
	token := M{"expires_at": time.Now().Add(time.Hour), "user": M{"id": "u-1", "name": Username}}
	if scoped {
		roles := []M{}
		for _, name := range c.generic.Roles {
			roles = append(roles, M{"id": "role-" + name, "name": name})
		}
		token["project"], token["roles"], token["catalog"] = M{"id": Project, "name": "flui tests"}, roles, c.catalog(r)
	}
	answer(w, 201, M{"token": token})
}

func (c *Cloud) catalog(r *http.Request) []M {
	base := "http://" + r.Host
	if r.TLS != nil {
		base = "https://" + r.Host
	}
	if c.generic.Clear {
		base = "http://cloud.example"
	}
	kinds := map[string]string{"compute": "compute/v2.1", "network": "network", "image": "image", "placement": "placement", "identity": "identity"}
	if c.generic.Storage != "none" {
		kinds[c.generic.Storage] = "volume/v3/" + Project
	}
	out := []M{}
	for kind, path := range kinds {
		ends := []M{}
		for _, region := range c.generic.Regions {
			address, inside := base+"/"+region+"/"+path, "http://127.0.0.1:1/"+path
			if c.generic.Internal {
				inside = address
			} else {
				ends = append(ends, M{"interface": "public", "region": region, "region_id": region, "url": address})
			}
			ends = append(ends, M{"interface": "internal", "region": region, "region_id": region, "url": inside})
		}
		out = append(out, M{"type": kind, "name": kind, "endpoints": ends})
	}
	return out
}
