package aws

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// The example AWS publishes for Signature Version 4: ListUsers on IAM.
func TestSignature(t *testing.T) {
	u, _ := url.Parse("https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08")
	head := map[string]string{"Content-Type": "application/x-www-form-urlencoded; charset=utf-8"}
	Key{ID: "AKIDEXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}.Sign("GET", u, head, nil, "iam", "us-east-1",
		time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	if want := "Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"; !strings.HasSuffix(head["Authorization"], want) {
		t.Fatal(head["Authorization"])
	}
}
