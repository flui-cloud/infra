package protocol

import (
	"strings"
	"testing"
)

func TestRedactFindsTheSecretInsideAFile(t *testing.T) {
	for name, file := range map[string]string{
		"yaml":              "clouds:\n  openstack:\n    auth:\n      application_credential_secret: \"s3cr3t-value\"\n",
		"yaml, plain":       "clouds:\n  a:\n    auth:\n      password: s3cr3t-value # mine\n",
		"yaml, single":      "auth:\n  password: 's3cr3t-value'\n",
		"json":              "{\n  \"password\": \"s3cr3t-value\",\n  \"x\": 1\n}",
		"shell":             "export OS_AUTH_TYPE=x\r\nexport OS_APPLICATION_CREDENTIAL_SECRET=s3cr3t-value\r\n",
		"shell, quoted":     "OS_USERNAME=me\nexport OS_PASSWORD=\"s3cr3t-value\"\n",
		"shell, mixed case": "a=b\nOs_Password='s3cr3t-value'\n",
		"json, one line":    `{"clouds":{"a":{"auth":{"username":"me","password":"s3cr3t-value"}}}}`,
		"yaml, one line":    "clouds: {a: {auth: {username: me, password: s3cr3t-value}}}",
		"yaml, in braces":   "clouds:\n  a:\n    auth: {username: me, password: 's3cr3t-value', user_id: x}\n",
	} {
		c := &Connection{Secrets: map[string]string{"credentials": file}}
		if got := Redact(c, "refused: s3cr3t-value"); strings.Contains(got, "s3cr3t") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestRedactUndoesTheQuotesOfAShell(t *testing.T) {
	c := &Connection{Secrets: map[string]string{"credentials": "a=b\nexport OS_PASSWORD=\"one\\\"two\\$three\\\\four\""}}
	if got := Redact(c, `said one"two$three\four`); got != "said [redacted]" {
		t.Fatal(got)
	}
}

func TestRedactReadsALineWithoutAValue(t *testing.T) {
	for _, file := range []string{"a: b\npassword: ,\nc: d", "a: b\npassword:\nc: d", "a: b\npassword: \"\nc: d", "a: b\npassword: ' ,\n"} {
		c := &Connection{Secrets: map[string]string{"credentials": file}}
		if got := Redact(c, "nothing to hide"); got != "nothing to hide" {
			t.Errorf("%q: %s", file, got)
		}
	}
}

func TestRedactLeavesTheOtherLines(t *testing.T) {
	c := &Connection{Secrets: map[string]string{"credentials": "region_name: RegionOne\nusername: somebody\npassword: s3cr3t-value\n"}}
	if got := Redact(c, "RegionOne has no room for somebody"); got != "RegionOne has no room for somebody" {
		t.Fatal(got)
	}
}
