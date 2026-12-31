// One of every Azure type, in one resource group. They name each other where
// they would in a real one, for the map draws those connections.

import { all, arm, at, authority, fails, sub } from "./lib.mjs";

const G = `${sub}/resourceGroups/rg-map`, N = `${G}/providers/Microsoft.Network`, C = `${G}/providers/Microsoft.Compute`, loc = "eastus";
const pr = (properties = {}, more = {}) => ({ location: loc, properties, ...more }), id = (i) => ({ id: i });
const base = async () => {
  await all(
    arm(`${N}/networkSecurityGroups/nsg-a`, pr()), arm(`${N}/routeTables/rt-a`, pr()), arm(`${N}/applicationSecurityGroups/asg-a`, pr()),
    ...["pip-nat", "pip-lb", "pip-agw", "pip-bas", "pip-fw", "pip-vgw"].map((n) => arm(`${N}/publicIPAddresses/${n}`, pr({ publicIPAllocationMethod: "Static" }, { sku: { name: "Standard" } }))),
    arm(`${G}/providers/Microsoft.ManagedIdentity/userAssignedIdentities/id-a`, pr()),
    arm(`${G}/providers/Microsoft.Storage/storageAccounts/stmapsweep`, pr({}, { kind: "StorageV2", sku: { name: "Standard_LRS" } })),
    arm(`${G}/providers/Microsoft.OperationalInsights/workspaces/log-a`, pr({ sku: { name: "PerGB2018" } })));
  await arm(`${N}/natGateways/nat-a`, pr({ publicIpAddresses: [id(`${N}/publicIPAddresses/pip-nat`)] }, { sku: { name: "Standard" } }));
  await all(arm(`${N}/virtualNetworks/vnet-a`, pr({ addressSpace: { addressPrefixes: ["10.40.0.0/16"] } })), arm(`${N}/virtualNetworks/vnet-b`, pr({ addressSpace: { addressPrefixes: ["10.41.0.0/16"] } })));
  const s = (n, i, more = {}) => arm(`${N}/virtualNetworks/vnet-a/subnets/${n}`, { properties: { addressPrefix: `10.40.${i}.0/24`, ...more } });
  await s("snet-a", 1, { networkSecurityGroup: id(`${N}/networkSecurityGroups/nsg-a`), routeTable: id(`${N}/routeTables/rt-a`), natGateway: id(`${N}/natGateways/nat-a`) });
  await s("GatewaySubnet", 2); await s("AzureBastionSubnet", 3); await s("AzureFirewallSubnet", 4); await s("snet-agw", 5);
};
const net = async () => {
  const sn = (n) => id(`${N}/virtualNetworks/vnet-a/subnets/${n}`), pip = (n) => id(`${N}/publicIPAddresses/${n}`);
  await all(
    arm(`${N}/virtualNetworks/vnet-a/virtualNetworkPeerings/a-to-b`, pr({ remoteVirtualNetwork: id(`${N}/virtualNetworks/vnet-b`) })),
    arm(`${N}/virtualNetworks/vnet-b/virtualNetworkPeerings/b-to-a`, pr({ remoteVirtualNetwork: id(`${N}/virtualNetworks/vnet-a`) })),
    arm(`${N}/networkSecurityGroups/nsg-a/securityRules/allow-https`, pr({ priority: 100, direction: "Inbound", access: "Allow", protocol: "Tcp", sourceAddressPrefix: "*", sourcePortRange: "*", destinationAddressPrefix: "*", destinationPortRange: "443" })),
    arm(`${N}/routeTables/rt-a/routes/to-fw`, pr({ addressPrefix: "10.99.0.0/16", nextHopType: "VirtualAppliance", nextHopIpAddress: "10.40.4.4" })),
    arm(`${N}/networkInterfaces/nic-a`, pr({ ipConfigurations: [{ name: "ip", properties: { subnet: sn("snet-a"), privateIPAllocationMethod: "Dynamic", applicationSecurityGroups: [id(`${N}/applicationSecurityGroups/asg-a`)] } }] })),
    arm(`${N}/loadBalancers/lb-a`, pr({ frontendIPConfigurations: [{ name: "f", properties: { publicIPAddress: pip("pip-lb") } }] }, { sku: { name: "Standard" } })),
    arm(`${N}/applicationGateways/agw-a`, pr({ gatewayIPConfigurations: [{ name: "g", properties: { subnet: sn("snet-agw") } }], frontendIPConfigurations: [{ name: "f", properties: { publicIPAddress: pip("pip-agw") } }] })),
    arm(`${N}/bastionHosts/bas-a`, pr({ ipConfigurations: [{ name: "i", properties: { subnet: sn("AzureBastionSubnet"), publicIPAddress: pip("pip-bas") } }] })),
    arm(`${N}/firewallPolicies/fwp-a`, pr()).then(() => arm(`${N}/azureFirewalls/fw-a`, pr({ firewallPolicy: id(`${N}/firewallPolicies/fwp-a`), ipConfigurations: [{ name: "i", properties: { subnet: sn("AzureFirewallSubnet"), publicIPAddress: pip("pip-fw") } }] }))),
    arm(`${N}/dnsZones/lab.example`, { location: "global", properties: {} }),
    arm(`${N}/privateDnsZones/privatelink.blob.core.windows.net`, { location: "global", properties: {} }).then(() => arm(`${N}/privateDnsZones/privatelink.blob.core.windows.net/virtualNetworkLinks/link-a`, { location: "global", properties: { virtualNetwork: id(`${N}/virtualNetworks/vnet-a`), registrationEnabled: false } })),
    arm(`${N}/networkWatchers/nw-a`, pr()),
    arm(`${N}/privateEndpoints/pe-a`, pr({ subnet: sn("snet-a"), privateLinkServiceConnections: [{ name: "c", properties: { privateLinkServiceId: `${G}/providers/Microsoft.Storage/storageAccounts/stmapsweep`, groupIds: ["blob"] } }] })),
    arm(`${N}/expressRouteCircuits/erc-a`, pr()), arm(`${N}/publicIPPrefixes/ippre-a`, pr({ prefixLength: 28 })), arm(`${N}/frontDoors/fd-a`, pr()),
    arm(`${N}/privateLinkServices/pls-a`, pr({ ipConfigurations: [{ name: "i", properties: { subnet: sn("snet-a") } }] })),
    arm(`${N}/virtualWans/vwan-a`, pr()).then(async () => { await arm(`${N}/virtualHubs/vhub-a`, pr({ virtualWan: id(`${N}/virtualWans/vwan-a`), addressPrefix: "10.60.0.0/24" })); await all(arm(`${N}/vpnGateways/vpng-a`, pr({ virtualHub: id(`${N}/virtualHubs/vhub-a`) })), arm(`${N}/vpnSites/site-a`, pr({ virtualWan: id(`${N}/virtualWans/vwan-a`) }))); }),
    (async () => {
      await all(arm(`${N}/localNetworkGateways/lgw-office`, pr({ gatewayIpAddress: "203.0.113.9", localNetworkAddressSpace: { addressPrefixes: ["192.168.50.0/24"] } })),
        arm(`${N}/virtualNetworkGateways/vgw-a`, pr({ gatewayType: "Vpn", vpnType: "RouteBased", sku: { name: "VpnGw1", tier: "VpnGw1" }, ipConfigurations: [{ name: "i", properties: { subnet: sn("GatewaySubnet"), publicIPAddress: pip("pip-vgw") } }] })));
      await arm(`${N}/connections/cn-office`, pr({ connectionType: "IPsec", sharedKey: "map-test-key-1", virtualNetworkGateway1: id(`${N}/virtualNetworkGateways/vgw-a`), localNetworkGateway2: id(`${N}/localNetworkGateways/lgw-office`) }));
    })(),
    (async () => {
      const tm = (n) => arm(`${N}/trafficManagerProfiles/${n}`, { location: "global", properties: { trafficRoutingMethod: "Priority", dnsConfig: { relativeName: n, ttl: 30 }, monitorConfig: { protocol: "HTTPS", port: 443, path: "/" } } });
      await all(tm("tm-parent"), tm("tm-child")); const T = `${N}/trafficManagerProfiles/tm-parent`;
      await all(arm(`${T}/azureEndpoints/to-pip`, { properties: { targetResourceId: pip("pip-lb").id, priority: 1 } }), arm(`${T}/externalEndpoints/outside`, { properties: { target: "partner.example.com", priority: 2 } }), arm(`${T}/nestedEndpoints/to-child`, { properties: { targetResourceId: `${N}/trafficManagerProfiles/tm-child`, minChildEndpoints: 1, priority: 3 } }));
    })());
};
const compute = async () => {
  await all(...[["availabilitySets/avail-a"], ["proximityPlacementGroups/ppg-a"], ["sshPublicKeys/key-a"], ["hostGroups/hg-a"], ["galleries/gal_a"]].map(([p]) => arm(`${C}/${p}`, pr(p.startsWith("host") ? { platformFaultDomainCount: 1 } : {}))),
    arm(`${C}/disks/disk-map`, pr({ diskSizeGB: 1, creationData: { createOption: "Empty" } }, { sku: { name: "Standard_LRS" } })).then(() => arm(`${C}/snapshots/snap-a`, pr({ creationData: { createOption: "Copy", sourceResourceId: `${C}/disks/disk-map` } }))));
  await arm(`${C}/virtualMachines/vm-map`, pr({ hardwareProfile: { vmSize: "Standard_B1s" }, availabilitySet: id(`${C}/availabilitySets/avail-a`), storageProfile: { imageReference: { publisher: "Canonical", offer: "ubuntu-24_04-lts", sku: "server", version: "latest" }, osDisk: { createOption: "FromImage", name: "os-map" } }, osProfile: { computerName: "vm-map", adminUsername: "azureuser", adminPassword: "Map-Test-1234" }, networkProfile: { networkInterfaces: [id(`${N}/networkInterfaces/nic-a`)] } }));
  await all(arm(`${C}/virtualMachines/vm-map/extensions/mon`, pr({ publisher: "Microsoft.Azure.Monitor", type: "AzureMonitorLinuxAgent", typeHandlerVersion: "1.0" })), arm(`${C}/images/img-a`, pr({ sourceVirtualMachine: id(`${C}/virtualMachines/vm-map`) })), arm(`${C}/virtualMachineScaleSets/vmss-a`, pr({}, { sku: { name: "Standard_B1s", capacity: 1 } })));
};
const messaging = async () => {
  const names = async (kind, ns, inner) => { const B = `${G}/providers/Microsoft.${kind}/namespaces/${ns}`, rule = { properties: { rights: ["Listen", "Send"] } }; await arm(B, pr({}, { sku: { name: "Standard", tier: "Standard" } })); await all(arm(`${B}/authorizationRules/app`, rule), arm(`${B}/networkRuleSets/default`, { properties: { defaultAction: "Allow" } }), inner(B, rule)); };
  await all(
    names("ServiceBus", "sbmapsweep", async (B, rule) => { await all(arm(`${B}/queues/q1`, { properties: {} }), arm(`${B}/topics/t1`, { properties: {} })); await all(arm(`${B}/queues/q1/authorizationRules/r`, rule), arm(`${B}/topics/t1/authorizationRules/r`, rule), arm(`${B}/topics/t1/subscriptions/s1`, { properties: {} })); await arm(`${B}/topics/t1/subscriptions/s1/rules/only-big`, { properties: { filterType: "SqlFilter", sqlFilter: { sqlExpression: "size > 10" } } }); }),
    names("EventHub", "ehmapsweep", async (B, rule) => { await arm(`${B}/eventhubs/hub1`, { properties: { partitionCount: 1, messageRetentionInDays: 1 } }); await all(arm(`${B}/eventhubs/hub1/authorizationRules/r`, rule), arm(`${B}/eventhubs/hub1/consumergroups/cg1`, { properties: {} })); }),
    names("Relay", "relaymapsweep", async (B, rule) => { await arm(`${B}/hybridConnections/hc1`, { properties: { requiresClientAuthorization: true } }); await arm(`${B}/hybridConnections/hc1/authorizationRules/r`, rule); }));
};
const store = async () => {
  const A = `${G}/providers/Microsoft.Storage/storageAccounts/stmapsweep`;
  await all(arm(`${A}/blobServices/default/containers/docs`, { properties: {} }), arm(`${A}/fileServices/default/shares/share-a`, { properties: { shareQuota: 5 } }), arm(`${A}/queueServices/default/queues/work`, { properties: {} }), arm(`${A}/tableServices/default/tables/ledger`, { properties: {} }),
    arm(`${A}/managementPolicies/default`, { properties: { policy: { rules: [{ name: "old", enabled: true, type: "Lifecycle", definition: { filters: { blobTypes: ["blockBlob"] }, actions: { baseBlob: { delete: { daysAfterModificationGreaterThan: 30 } } } } }] } } }));
  for (const s of ["blobServices", "fileServices", "queueServices", "tableServices"]) await arm(`${A}/${s}/default`, { properties: {} });
};
const data = async () => {
  const D = `${G}/providers`, PG = `${D}/Microsoft.DBforPostgreSQL/flexibleServers/psql-map`;
  await all(
    arm(PG, pr({ version: "15", administratorLogin: "mapadmin", administratorLoginPassword: "Map-Test-1234", storage: { storageSizeGB: 32 }, authConfig: { activeDirectoryAuth: "Enabled", passwordAuth: "Enabled", tenantId: "00000000-0000-0000-0000-000000000001" } }, { sku: { name: "Standard_D2s_v3", tier: "GeneralPurpose" } })).then(async () => { await arm(`${PG}/databases/shop`, { properties: { charset: "UTF8", collation: "en_US.utf8" } }); await arm(`${PG}/firewallRules/office`, { properties: { startIpAddress: "10.0.0.1", endIpAddress: "10.0.0.9" } }); await arm(`${PG}/administrators/22222222-2222-2222-2222-222222222222`, { properties: { principalType: "User", principalName: "ana@lab.example", tenantId: "00000000-0000-0000-0000-000000000001" } }); await arm(`${PG}/backups/before-change`, {}); }),
    arm(`${D}/Microsoft.DBforMySQL/flexibleServers/mysql-a`, pr()), arm(`${D}/Microsoft.DocumentDB/databaseAccounts/cosmos-a`, pr({ databaseAccountOfferType: "Standard" })), arm(`${D}/Microsoft.Cache/redis/redis-map`, pr({ sku: { name: "Basic", family: "C", capacity: 0 } })),
    arm(`${D}/Microsoft.Sql/servers/sql-a`, pr({ administratorLogin: "sa1", administratorLoginPassword: "Map-Test-1234" })).then(() => all(arm(`${D}/Microsoft.Sql/servers/sql-a/databases/db1`, pr()), arm(`${D}/Microsoft.Sql/servers/sql-a/firewallRules/office`, { properties: { startIpAddress: "10.0.0.1", endIpAddress: "10.0.0.9" } }))),
    arm(`${D}/Microsoft.KeyVault/vaults/kv-map`, pr({ tenantId: "00000000-0000-0000-0000-000000000001", sku: { family: "A", name: "standard" }, enableRbacAuthorization: true })),
    arm(`${D}/Microsoft.ContainerRegistry/registries/acrmap`, pr({ adminUserEnabled: true }, { sku: { name: "Basic" } })),
    ...["Batch/batchAccounts/batchmap", "RecoveryServices/vaults/rsv-a", "DataProtection/backupVaults/bv-a", "Cdn/profiles/cdn-a", "Logic/workflows/logic-a", "Web/staticSites/swa-a", "ApiManagement/service/apim-map", "Insights/actionGroups/ag-a", "Insights/components/appi-a"].map((p) => arm(`${D}/Microsoft.${p}`, pr({ publisherName: "Lab", publisherEmail: "lab@example.com" }, { sku: { name: "Standard" }, kind: p.includes("components") ? "web" : undefined }))),
    arm(`${D}/Microsoft.ContainerInstance/containerGroups/aci-a`, pr({ osType: "Linux", containers: [] })),
    arm(`${D}/Microsoft.OperationsManagement/solutions/ContainerInsights(log-a)`, pr({ workspaceResourceId: `${D}/Microsoft.OperationalInsights/workspaces/log-a` })));
};
const gov = async () => {
  const V = `${C}/virtualMachines/vm-map`, A = `${G}/providers/Microsoft.Authorization`, I = `${G}/providers/Microsoft.Insights`, pd = `${sub}/providers/Microsoft.Authorization/policyDefinitions/need-tag`;
  const tpl = { $schema: "https://schema.management.azure.com/schemas/2019-04-01/deploymentTemplate.json#", contentVersion: "1.0.0.0", resources: [{ type: "Microsoft.Network/applicationSecurityGroups", apiVersion: "2023-09-01", name: "asg-tpl", location: loc, properties: {} }] }, tpl2 = { ...tpl, resources: [{ ...tpl.resources[0], name: "asg-stack" }] };
  await all(
    arm(pd, { properties: { policyType: "Custom", mode: "Indexed", policyRule: { if: { field: "tags", exists: "false" }, then: { effect: "audit" } } } }).then(() => arm(`${A}/policyAssignments/need-tag-rg`, { properties: { policyDefinitionId: pd } })),
    arm(`${A}/roleAssignments/33333333-3333-3333-3333-333333333333`, { properties: { roleDefinitionId: `${sub}/providers/Microsoft.Authorization/roleDefinitions/acdd72a7-3385-48ef-bd42-f606fba81ae7`, principalId: "44444444-4444-4444-4444-444444444444", principalType: "ServicePrincipal" } }),
    arm(`/providers/Microsoft.Management/managementGroups/mg-lab`, { properties: { displayName: "Lab" } }),
    arm(`${G}/providers/Microsoft.Resources/deployments/dep-a`, { properties: { mode: "Incremental", template: tpl } }),
    arm(`${G}/providers/Microsoft.Resources/deploymentStacks/stack-a`, { properties: { template: tpl2, actionOnUnmanage: { resources: "delete" }, denySettings: { mode: "none" } } }),
    arm(`${I}/metricAlerts/cpu-any`, { location: "global", properties: { severity: 3, enabled: true, scopes: [V], evaluationFrequency: "PT1M", windowSize: "PT5M", criteria: { "odata.type": "Microsoft.Azure.Monitor.SingleResourceMultipleMetricCriteria", allOf: [] }, actions: [{ actionGroupId: `${I}/actionGroups/ag-a` }] } }),
    arm(`${I}/autoscaleSettings/as-a`, pr({ targetResourceUri: `${C}/virtualMachineScaleSets/vmss-a`, profiles: [] })),
    arm(`${G}/providers/Microsoft.KeyVault/vaults/kv-map/providers/Microsoft.Insights/diagnosticSettings/diag-a`, { properties: { workspaceId: `${G}/providers/Microsoft.OperationalInsights/workspaces/log-a`, logs: [] } }),
    arm(`${N}/dnsZones/lab.example/providers/Microsoft.Authorization/locks/keep`, { properties: { level: "CanNotDelete" } }));
};
const web = async () => {
  const W = `${G}/providers/Microsoft.Web`, E = `${G}/providers/Microsoft.App`, log = `${G}/providers/Microsoft.OperationalInsights/workspaces/log-a`;
  await arm(`${W}/serverfarms/asp-a`, pr({ reserved: true }, { kind: "linux", sku: { name: "S1", tier: "Standard" } }));
  await all(
    arm(`${W}/sites/web-map`, pr({ serverFarmId: `${W}/serverfarms/asp-a`, siteConfig: { linuxFxVersion: "DOCKER|nginx:alpine", appSettings: [{ name: "BLOB", value: `https://kv-map.vault.nimbus.localhost:${new URL(at.azure).port}/` }] } }, { kind: "app,linux,container" })).then(() => arm(`${W}/sites/web-map/slots/staging`, pr({ serverFarmId: `${W}/serverfarms/asp-a` }, { kind: "app,linux" }))),
    arm(`${W}/sites/func-map`, pr({ serverFarmId: `${W}/serverfarms/asp-a`, siteConfig: { appSettings: [] } }, { kind: "functionapp,linux" })),
    arm(`${E}/managedEnvironments/env-a`, pr({ appLogsConfiguration: { destination: "azure-monitor" } })).then(() => all(
      arm(`${E}/managedEnvironments/env-a/storages/files`, { properties: { azureFile: { accountName: "stmapsweep", accountKey: "bWFw", shareName: "share-a", accessMode: "ReadOnly" } } }),
      arm(`${E}/containerApps/app-map`, pr({ managedEnvironmentId: `${E}/managedEnvironments/env-a`, configuration: { ingress: { external: true, targetPort: 80 } }, template: { containers: [{ name: "main", image: "nginx:alpine" }], scale: { minReplicas: 1, maxReplicas: 1 } } })),
      arm(`${E}/jobs/job-map`, pr({ environmentId: `${E}/managedEnvironments/env-a`, configuration: { triggerType: "Manual", replicaTimeout: 60, manualTriggerConfig: { parallelism: 1, replicaCompletionCount: 1 } }, template: { containers: [{ name: "j", image: "alpine:3.20", command: ["true"] }] } })))));
};
const events = async () => {
  const E = `${G}/providers/Microsoft.EventGrid`, A = `${G}/providers/Microsoft.Storage/storageAccounts/stmapsweep`, ns = `${E}/namespaces/egns-a`;
  const es = { properties: { destination: { endpointType: "StorageQueue", properties: { resourceId: A, queueName: "work" } }, filter: {} } };
  const pem = await authority();
  await all(
    arm(`${E}/topics/egt-a`, pr()).then(() => all(arm(`${E}/topics/egt-a/eventSubscriptions/es-t`, es))),
    arm(`${E}/domains/egd-a`, pr()).then(async () => { await arm(`${E}/domains/egd-a/topics/dt1`, {}); await all(arm(`${E}/domains/egd-a/eventSubscriptions/es-d`, es), arm(`${E}/domains/egd-a/topics/dt1/eventSubscriptions/es-dt`, es)); }),
    arm(`${E}/systemTopics/egst-kv`, pr({ source: `${G}/providers/Microsoft.KeyVault/vaults/kv-map`, topicType: "Microsoft.KeyVault.vaults" })).then(() => all(arm(`${E}/systemTopics/egst-kv/eventSubscriptions/es-s`, es),
      arm(`${E}/systemTopics/egst-kv/eventSubscriptions/al`, { properties: { destination: { endpointType: "MonitorAlert", properties: { severity: "Sev3", actionGroups: [`${G}/providers/Microsoft.Insights/actionGroups/ag-a`] } }, eventDeliverySchema: "CloudEventSchemaV1_0" } }))),
    arm(`${A}/providers/Microsoft.EventGrid/eventSubscriptions/es-st`, es),
    arm(`${E}/partnerRegistrations/egpr-a`, { location: "global", properties: {} }).then(() => arm(`${E}/partnerNamespaces/egpn-a`, pr({ partnerRegistrationFullyQualifiedId: `${E}/partnerRegistrations/egpr-a` }))),
    arm(ns, pr({ topicSpacesConfiguration: { state: "Enabled" } }, { sku: { name: "Standard", capacity: 1 } })).then(async () => {
      await all(arm(`${ns}/topics/nt1`, { properties: { publisherType: "Custom", inputSchema: "CloudEventSchemaV1_0" } }).then(() => arm(`${ns}/topics/nt1/eventSubscriptions/es-n`, { properties: { deliveryConfiguration: { deliveryMode: "Queue", queue: { receiveLockDurationInSeconds: 60, maxDeliveryCount: 3 } }, eventDeliverySchema: "CloudEventSchemaV1_0" } })),
        arm(`${ns}/caCertificates/ca1`, { properties: { encodedCertificate: pem } }), arm(`${ns}/clientGroups/sensors`, { properties: { query: "attributes.type = 'sensor'" } }), arm(`${ns}/topicSpaces/ts1`, { properties: { topicTemplates: ["lab/#"] } }),
        arm(`${ns}/clients/sensor1`, { properties: { state: "Enabled", authenticationName: "sensor1", clientCertificateAuthentication: { validationScheme: "SubjectMatchesAuthenticationName" }, attributes: { type: "sensor" } } }));
      await arm(`${ns}/permissionBindings/pb1`, { properties: { topicSpaceName: "ts1", clientGroupName: "sensors", permission: "Publisher" } });
    }));
};
const aks = async () => { const K = `${G}/providers/Microsoft.ContainerService/managedClusters/aks-map`; await arm(K, pr({ dnsPrefix: "aksmap", agentPoolProfiles: [{ name: "system", count: 1, vmSize: "Standard_B2s", mode: "System" }] }, { identity: { type: "SystemAssigned" } })); await arm(`${K}/agentPools/user1`, { properties: { count: 0, vmSize: "Standard_B2s", mode: "User" } }); };

// An event for the alert: a secret is written to the vault, whose system topic
// has a subscription that raises one.
const alert = async () => {
  const port = new URL(at.azure).port, token = [{ alg: "none" }, { oid: "00000000-0000-0000-0000-000000000002", appid: "map", aud: `https://vault.nimbus.localhost:${port}` }].map((x) => Buffer.from(JSON.stringify(x)).toString("base64url")).join(".") + ".";
  const r = await fetch(`https://kv-map.vault.nimbus.localhost:${port}/secrets/s1?api-version=7.4`, { method: "PUT", headers: { "Content-Type": "application/json", Authorization: "Bearer " + token }, body: '{"value":"x"}' });
  if (!r.ok) fails.push(`a secret for the alert: ${r.status} ${await r.text()}`);
};

export async function azure() {
  await arm(G, { location: loc, tags: { for: "the map test" } });
  await base();
  await all(aks(), net().then(compute), store(), messaging(), data());
  await all(gov(), web(), events());
  await alert();
}
