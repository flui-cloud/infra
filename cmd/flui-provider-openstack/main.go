// Command flui-provider-openstack is the module for any OpenStack cloud.
package main

import "github.com/flui-cloud/infra/providers/openstack"

func main() { openstack.Module().Main() }
