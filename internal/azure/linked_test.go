package azure

import (
	"testing"
)

// Whoever may write everything in one group may not use what is in another.
func TestAWriteNeedsPermissionOnWhatItUses(t *testing.T) {
	srv, _ := newEnforcingTestServer(t, "")
	mine, theirs := rgPath("mine"), rgPath("theirs")
	const network, compute = "/providers/Microsoft.Network/", "/providers/Microsoft.Compute/"
	props := func(p map[string]any) map[string]any { return map[string]any{"location": "eastus", "properties": p} }
	ref := func(id string) map[string]any { return map[string]any{"id": id} }
	for _, g := range []string{mine, theirs} {
		do(t, srv, "PUT", g, map[string]any{"location": "eastus"})
		do(t, srv, "PUT", g+network+"virtualNetworks/v", props(map[string]any{"addressSpace": map[string]any{"addressPrefixes": []any{"10.0.0.0/16"}},
			"subnets": []any{map[string]any{"name": "a", "properties": map[string]any{"addressPrefix": "10.0.1.0/24"}}}}))
		do(t, srv, "PUT", g+network+"networkSecurityGroups/n", props(map[string]any{}))
		do(t, srv, "PUT", g+compute+"disks/d", props(map[string]any{"diskSizeGB": 4, "creationData": map[string]any{"createOption": "Empty"}}))
	}
	assign(t, srv, mine, roleContrib, appPrincipal)

	nic := func(subnet, group string) map[string]any {
		return props(map[string]any{"networkSecurityGroup": ref(group), "ipConfigurations": []any{
			map[string]any{"name": "main", "properties": map[string]any{"subnet": ref(subnet)}}}})
	}
	vm := func(disk map[string]any) map[string]any {
		return props(map[string]any{"storageProfile": map[string]any{"dataDisks": []any{disk}}})
	}
	disk := func(g, del string) map[string]any {
		return map[string]any{"lun": 0, "createOption": "Attach", "deleteOption": del, "managedDisk": ref(g + compute + "disks/d")}
	}
	const subnet, group, nics, vms = network + "virtualNetworks/v/subnets/a", network + "networkSecurityGroups/n", network + "networkInterfaces/", compute + "virtualMachines/"
	try := func(want int, method, path string, body any) {
		t.Helper()
		code, got := asPrincipal(t, srv, appPrincipal, method, path, body)
		if said := str(objAt(got, "error")["code"]); want == 403 && (code != 403 || said != "LinkedAuthorizationFailed") || want == 200 && code >= 300 {
			t.Errorf("%s %s: %d %v, want %d", method, path, code, got, want)
		}
	}
	try(200, "PUT", mine+nics+"ok", nic(mine+subnet, mine+group))
	try(403, "PUT", mine+nics+"bad", nic(theirs+subnet, mine+group))
	try(403, "PUT", mine+nics+"bad", nic(mine+subnet, theirs+group+"/"))
	try(403, "PUT", mine+nics+"bad", props(map[string]any{"ipConfigurations": []any{map[string]any{"name": "main",
		"properties": map[string]any{"Subnet": map[string]any{"ID": theirs + subnet}}}}}))
	do(t, srv, "PUT", theirs+network+"localNetworkGateways/office", props(map[string]any{"gatewayIpAddress": "203.0.113.9", "localNetworkAddressSpace": map[string]any{"addressPrefixes": []any{"10.9.0.0/16"}}}))
	try(403, "PUT", mine+network+"connections/c", props(map[string]any{"connectionType": "IPsec", "localNetworkGateway2": ref(theirs + network + "localNetworkGateways/office")}))
	try(403, "PATCH", mine+nics+"ok", nic(mine+subnet, theirs+group))
	try(403, "PUT", mine+network+"virtualNetworks/v/virtualNetworkPeerings/p", props(map[string]any{"remoteVirtualNetwork": ref(theirs + network + "virtualNetworks/v")}))
	try(403, "PUT", mine+network+"virtualNetworks/v", props(map[string]any{"addressSpace": map[string]any{"addressPrefixes": []any{"10.0.0.0/16"}},
		"subnets": []any{map[string]any{"name": "a", "properties": map[string]any{"addressPrefix": "10.0.1.0/24", "networkSecurityGroup": ref(theirs + group)}}}}))

	try(403, "PUT", mine+vms+"m", vm(disk(theirs, "Detach")))
	try(200, "PUT", mine+vms+"m", vm(disk(mine, "Detach")))
	try(200, "PUT", mine+vms+"m", vm(disk(mine, "Delete")))
	try(403, "POST", mine+vms+"m/attachDetachDataDisks", map[string]any{"dataDisksToAttach": []any{map[string]any{"diskId": theirs + compute + "disks/d"}}})

	// A private endpoint leads past a firewall, so it needs who may approve it, or
	// waits for them.
	const vault, ends = "/providers/Microsoft.KeyVault/vaults/", network + "privateEndpoints/"
	for g, name := range map[string]string{mine: "kvmine", theirs: "kvtheirs"} {
		do(t, srv, "PUT", g+vault+name, props(map[string]any{"tenantId": "00000000-0000-0000-0000-000000000001", "sku": map[string]any{"family": "A", "name": "standard"}, "enableRbacAuthorization": true}))
	}
	end := func(list, to string) map[string]any {
		return props(map[string]any{"subnet": ref(mine + subnet), list: []any{map[string]any{"name": "c",
			"properties": map[string]any{"privateLinkServiceId": to, "groupIds": []any{"vault"}}}}})
	}
	try(200, "PUT", mine+ends+"e", end("privateLinkServiceConnections", mine+vault+"kvmine"))
	try(403, "PUT", mine+ends+"f", end("privateLinkServiceConnections", theirs+vault+"kvtheirs"))
	do(t, srv, "PUT", mine+ends+"theirs", end("privateLinkServiceConnections", theirs+vault+"kvtheirs"))
	try(200, "PUT", mine+ends+"theirs", end("privateLinkServiceConnections", theirs+vault+"kvtheirs"))
	do(t, srv, "PUT", mine+network+"virtualNetworks/other", props(map[string]any{"addressSpace": map[string]any{"addressPrefixes": []any{"10.5.0.0/16"}},
		"subnets": []any{map[string]any{"name": "a", "properties": map[string]any{"addressPrefix": "10.5.1.0/24"}}}}))
	moved := end("privateLinkServiceConnections", theirs+vault+"kvtheirs")
	objAt(moved, "properties")["subnet"] = ref(mine + network + "virtualNetworks/other/subnets/a")
	try(403, "PUT", mine+ends+"theirs", moved)
	try(200, "PUT", mine+ends+"g", end("manualPrivateLinkServiceConnections", theirs+vault+"kvtheirs"))

	// What somebody else has joined may be written back as it is, by whoever may
	// write the interface.
	do(t, srv, "PUT", mine+nics+"shared", nic(theirs+subnet, theirs+group))
	_, read := do(t, srv, "GET", mine+nics+"shared", nil)
	try(200, "PUT", mine+nics+"shared", read)

	// A role that may join, and one that may use a disk and not delete it.
	assign(t, srv, theirs+subnet, roleNetwork, appPrincipal)
	try(200, "PUT", mine+nics+"joined", nic(theirs+subnet, mine+group))
}

// A lock and a stack's deny assignment keep a disk whatever becomes of its machine.
func TestAProtectedDiskOutlivesItsMachine(t *testing.T) {
	srv, _ := newTestServer(t)
	g := rgPath("rg")
	do(t, srv, "PUT", g, map[string]any{"location": "eastus"})
	const disks, vm = "/providers/Microsoft.Compute/disks/", "/providers/Microsoft.Compute/virtualMachines/m"
	list := []any{}
	for i, name := range []string{"kept", "gone"} {
		do(t, srv, "PUT", g+disks+name, map[string]any{"location": "eastus", "properties": map[string]any{"diskSizeGB": 4, "creationData": map[string]any{"createOption": "Empty"}}})
		list = append(list, map[string]any{"lun": i, "createOption": "Attach", "deleteOption": "Delete", "managedDisk": map[string]any{"id": g + disks + name}})
	}
	machine := map[string]any{"location": "eastus", "properties": map[string]any{"storageProfile": map[string]any{"dataDisks": list}}}
	if code, got := do(t, srv, "PUT", g+vm, machine); code >= 300 {
		t.Fatal(code, got)
	}
	putLock(t, srv, g+disks+"kept", "l", "CanNotDelete")
	do(t, srv, "DELETE", g+vm, nil)
	testServers[srv].waitForProvisions()
	eventuallyGone(t, testServers[srv], g+disks+"gone")
	if code, _ := do(t, srv, "GET", g+disks+"kept", nil); code != 200 {
		t.Error("the locked disk went with it")
	}
	// One that a stack protects is not put to use by a machine either.
	protected := map[string]any{"type": "Microsoft.Compute/disks", "apiVersion": "2024-03-02", "name": "stacked", "location": "eastus",
		"properties": map[string]any{"diskSizeGB": 4, "creationData": map[string]any{"createOption": "Empty"}}}
	putStack(t, srv, "", stackPath("rg", "st"), stackBody("detach", map[string]any{"mode": "denyWriteAndDelete", "excludedPrincipals": []any{DefaultObjectID}}, protected))
	machine["properties"].(map[string]any)["storageProfile"] = map[string]any{"dataDisks": []any{map[string]any{"lun": 0, "createOption": "Attach", "managedDisk": map[string]any{"id": g + disks + "stacked"}}}}
	if code, got := asPrincipal(t, srv, somebody, "PUT", g+vm, machine); code != 403 || errorCode(got) != "DenyAssignmentAuthorizationFailed" {
		t.Error(code, got)
	}
	// Somebody whom the stack lets through attached it to go with the machine, and
	// whoever deletes the machine is not that one.
	objAt(machine, "properties", "storageProfile")["dataDisks"].([]any)[0].(map[string]any)["deleteOption"] = "Delete"
	if code, got := asPrincipal(t, srv, DefaultObjectID, "PUT", g+vm, machine); code >= 300 {
		t.Fatal(code, got)
	}
	asPrincipal(t, srv, somebody, "DELETE", g+vm, nil)
	eventuallyGone(t, testServers[srv], g+vm)
	testServers[srv].waitForProvisions()
	if code, _ := do(t, srv, "GET", g+disks+"stacked", nil); code != 200 {
		t.Error("the disk that the stack protects is gone")
	}
}
