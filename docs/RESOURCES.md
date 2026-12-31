# Every resource Nimbus understands

A complete list, generated from the source rather than written by hand:
Azure's table comes from `internal/ui/static/types-azure.js`, which
`TestEverySpecTypeHasABadge` and `TestEveryHookedTypeHasABadge` keep in step
with the server, and the AWS and GCP tables come from their own equivalents.

If a type is in neither, Nimbus does not model it. That is not silent: an
unknown Azure type still round-trips through the generic ARM path, an
unknown AWS action answers `InvalidAction` naming the service, and the
activity feed shows both in red — which is how you find out.

- [What the markers mean](#what-the-markers-mean)
- [Azure](#azure)
- [AWS](#aws)
- [Google Cloud](#google-cloud)
- [Kubernetes](#kubernetes)
- [What is deliberately not modelled](#what-is-deliberately-not-modelled)

---

## What the markers mean

| Marker | Meaning |
|---|---|
| **runs** | Something really happens: a container starts, an image is built, a cluster comes up. These are backed by an engine (`internal/engines`), and a `terraform apply` of one genuinely waits for it. |
| hook | Hand-written behaviour beyond storing JSON — server-generated fields, parent/child mirroring, long-running creates, data planes, delete cascades. |
| spec | Modelled from Microsoft's own OpenAPI specs by `tools/specgen`. It round-trips faithfully — create, read, update, delete, list, clean plan — and nothing runs. |

"spec" is not second-class. For most resources, round-tripping faithfully
*is* the whole job: an availability set that stores and returns what the
provider sent is indistinguishable from the real one, to Terraform.

## Azure

The data plane for storage, Key Vault, Functions and Log
Analytics is real; see [CLIENTS.md](CLIENTS.md) for how to point a client
at each.

| Type | |
|---|---|
| `microsoft.alertsmanagement/alerts` | hook |
| `microsoft.apimanagement/service` | hook |
| `microsoft.app/containerapps` | **runs** |
| `microsoft.app/jobs` | **runs** |
| `microsoft.app/managedenvironments` | hook |
| `microsoft.app/managedenvironments/storages` | hook |
| `microsoft.authorization/locks` | hook |
| `microsoft.authorization/policyassignments` | spec |
| `microsoft.authorization/policydefinitions` | spec |
| `microsoft.authorization/roleassignments` | hook |
| `microsoft.cache/redis` | hook |
| `microsoft.compute/availabilitysets` | spec |
| `microsoft.compute/disks` | **runs** on a virtual machine |
| `microsoft.compute/galleries` | spec |
| `microsoft.compute/images` | spec |
| `microsoft.compute/proximityplacementgroups` | spec |
| `microsoft.compute/snapshots` | spec |
| `microsoft.compute/sshpublickeys` | spec |
| `microsoft.compute/virtualmachines` | **runs** |
| `microsoft.compute/virtualmachines/extensions` | spec |
| `microsoft.compute/virtualmachinescalesets` | spec |
| `microsoft.containerinstance/containergroups` | spec |
| `microsoft.containerregistry/registries` | **runs** |
| `microsoft.containerservice/managedclusters` | **runs** |
| `microsoft.containerservice/managedclusters/agentpools` | **runs** |
| `microsoft.dbformysql/flexibleservers` | spec |
| `microsoft.dbforpostgresql/flexibleservers` | **runs** |
| `microsoft.dbforpostgresql/flexibleservers/administrators` | hook |
| `microsoft.dbforpostgresql/flexibleservers/backups` | **runs** |
| `microsoft.dbforpostgresql/flexibleservers/databases` | **runs** |
| `microsoft.dbforpostgresql/flexibleservers/firewallrules` | hook |
| `microsoft.documentdb/databaseaccounts` | spec |
| `microsoft.eventgrid/domains` | hook |
| `microsoft.eventgrid/domains/eventsubscriptions` | hook |
| `microsoft.eventgrid/domains/topics` | hook |
| `microsoft.eventgrid/domains/topics/eventsubscriptions` | hook |
| `microsoft.eventgrid/eventsubscriptions` | hook |
| `microsoft.eventgrid/namespaces/cacertificates` | hook |
| `microsoft.eventgrid/namespaces/clientgroups` | hook |
| `microsoft.eventgrid/namespaces/clients` | hook |
| `microsoft.eventgrid/namespaces/permissionbindings` | hook |
| `microsoft.eventgrid/namespaces` | hook |
| `microsoft.eventgrid/namespaces/topics` | hook |
| `microsoft.eventgrid/namespaces/topics/eventsubscriptions` | hook |
| `microsoft.eventgrid/namespaces/topicspaces` | hook |
| `microsoft.eventgrid/partnernamespaces` | hook |
| `microsoft.eventgrid/partnerregistrations` | hook |
| `microsoft.eventgrid/systemtopics` | hook |
| `microsoft.eventgrid/systemtopics/eventsubscriptions` | hook |
| `microsoft.eventgrid/topics` | hook |
| `microsoft.eventgrid/topics/eventsubscriptions` | hook |
| `microsoft.eventhub/namespaces` | hook |
| `microsoft.eventhub/namespaces/authorizationrules` | hook |
| `microsoft.eventhub/namespaces/eventhubs` | hook |
| `microsoft.eventhub/namespaces/eventhubs/authorizationrules` | hook |
| `microsoft.eventhub/namespaces/eventhubs/consumergroups` | hook |
| `microsoft.eventhub/namespaces/networkrulesets` | hook |
| `microsoft.insights/actiongroups` | spec |
| `microsoft.insights/autoscalesettings` | spec |
| `microsoft.insights/components` | spec |
| `microsoft.insights/diagnosticsettings` | hook |
| `microsoft.insights/metricalerts` | spec |
| `microsoft.keyvault/vaults` | **runs** |
| `microsoft.logic/workflows` | spec |
| `microsoft.managedidentity/userassignedidentities` | hook |
| `microsoft.management/managementgroups` | hook |
| `microsoft.network/applicationgateways` | spec |
| `microsoft.network/applicationsecuritygroups` | spec |
| `microsoft.network/azurefirewalls` | spec |
| `microsoft.network/bastionhosts` | spec |
| `microsoft.network/connections` | hook |
| `microsoft.network/dnszones` | spec |
| `microsoft.network/firewallpolicies` | spec |
| `microsoft.network/loadbalancers` | spec |
| `microsoft.network/localnetworkgateways` | hook |
| `microsoft.network/natgateways` | spec |
| `microsoft.network/networkinterfaces` | hook |
| `microsoft.network/networksecuritygroups` | hook |
| `microsoft.network/networksecuritygroups/securityrules` | hook |
| `microsoft.network/networkwatchers` | spec |
| `microsoft.network/privatednszones` | spec |
| `microsoft.network/privatednszones/virtualnetworklinks` | spec |
| `microsoft.network/privateendpoints` | spec |
| `microsoft.network/publicipaddresses` | hook |
| `microsoft.network/routetables` | hook |
| `microsoft.network/routetables/routes` | hook |
| `microsoft.network/trafficmanagerprofiles` | hook |
| `microsoft.network/trafficmanagerprofiles/azureendpoints` | hook |
| `microsoft.network/trafficmanagerprofiles/externalendpoints` | hook |
| `microsoft.network/trafficmanagerprofiles/nestedendpoints` | hook |
| `microsoft.network/virtualnetworkgateways` | hook |
| `microsoft.network/virtualnetworks` | hook |
| `microsoft.network/virtualnetworks/subnets` | hook |
| `microsoft.network/virtualnetworks/virtualnetworkpeerings` | hook |
| `microsoft.operationalinsights/workspaces` | hook |
| `microsoft.relay/namespaces` | hook |
| `microsoft.relay/namespaces/authorizationrules` | hook |
| `microsoft.relay/namespaces/hybridconnections` | hook |
| `microsoft.relay/namespaces/hybridconnections/authorizationrules` | hook |
| `microsoft.relay/namespaces/networkrulesets` | hook |
| `microsoft.resources/deployments` | hook |
| `microsoft.resources/deploymentstacks` | hook |
| `microsoft.resources/resourcegroups` | hook |
| `microsoft.resources/subscriptions` | spec |
| `microsoft.servicebus/namespaces` | hook |
| `microsoft.servicebus/namespaces/authorizationrules` | hook |
| `microsoft.servicebus/namespaces/networkrulesets` | hook |
| `microsoft.servicebus/namespaces/queues` | hook |
| `microsoft.servicebus/namespaces/queues/authorizationrules` | hook |
| `microsoft.servicebus/namespaces/topics` | hook |
| `microsoft.servicebus/namespaces/topics/authorizationrules` | hook |
| `microsoft.servicebus/namespaces/topics/subscriptions` | hook |
| `microsoft.servicebus/namespaces/topics/subscriptions/rules` | hook |
| `microsoft.sql/servers` | spec |
| `microsoft.sql/servers/databases` | spec |
| `microsoft.sql/servers/firewallrules` | spec |
| `microsoft.storage/storageaccounts` | **runs** |
| `microsoft.storage/storageaccounts/blobservices` | hook |
| `microsoft.storage/storageaccounts/blobservices/containers` | **runs** |
| `microsoft.storage/storageaccounts/fileservices` | hook |
| `microsoft.storage/storageaccounts/fileservices/shares` | **runs** |
| `microsoft.storage/storageaccounts/managementpolicies` | hook |
| `microsoft.storage/storageaccounts/queueservices` | spec |
| `microsoft.storage/storageaccounts/queueservices/queues` | **runs** |
| `microsoft.storage/storageaccounts/tableservices` | spec |
| `microsoft.storage/storageaccounts/tableservices/tables` | **runs** |
| `microsoft.web/serverfarms` | hook |
| `microsoft.web/sites` | **runs** |
| `microsoft.web/sites/slots` | spec |
| `microsoft.web/staticsites` | spec |

Event Grid's subscriptions really deliver: to a storage queue, a webhook on a
Nimbus hostname, an Azure Function, a Service Bus queue or topic, an event hub,
a Relay hybrid connection, a namespace topic or an Azure Monitor alert. Event
Grid **namespaces** have topics, pull and push delivery and an MQTT broker.
Service Bus and Event Hubs keep messages and speak AMQP 1.0, and Relay carries
WebSockets and HTTP requests. The rows for private endpoints, geo-recovery and
the other parts Nimbus does not have are there to refuse by name.
A lock really refuses, a diagnostic setting fills a Log Analytics
workspace, a storage lifecycle policy's rules run, and an API Management
service is soft-deleted. Traffic Manager, API Management, load balancers and
application gateways route no traffic. Security rules, application security
groups, route tables, NAT gateways and peerings do decide what a virtual
machine reaches.

### Azure data planes

Each is reached by **hostname**, which is why each needs its own
certificate SAN and, from inside a container, its own host alias.

| Service | Address | Auth |
|---|---|---|
| Blob | `{account}.blob.core.nimbus.localhost:4701` | Shared Key or SAS (verified), or Bearer (checked; roles decide under `--enforce-iam`) |
| Data Lake Storage | `{account}.dfs.core.nimbus.localhost:4701` | as blob, over the same containers. Directories, renames and ACLs need `isHnsEnabled` |
| Queue | `{account}.queue.core.nimbus.localhost:4701` | as blob |
| Table | `{account}.table.core.nimbus.localhost:4701` | as blob, but a **different signing scheme** |
| File | `{account}.file.core.nimbus.localhost:4701` | as blob; a bearer token also needs `x-ms-file-request-intent: backup`. Shares, directories and files over REST. Mounted over SMB 3 on 4706 with the account's key, or over NFS 4.1 on 4710 |
| Key Vault | `{vault}.vault.nimbus.localhost:4701` | Bearer, after a 401 challenge; **data actions ARE enforced** |
| Service Bus, Event Hubs | `{namespace}.servicebus.nimbus.localhost`, port 5671 (AMQP 1.0 over TLS), or `:4701/$servicebus/websocket` | Shared access signature (verified) or Bearer (checked; roles decide under `--enforce-iam`) |
| PostgreSQL | `{server}.postgres.database.nimbus.localhost`, port 5432 (TLS) | the server's own roles and passwords, after its firewall rules |
| Relay | `{namespace}.servicebus.nimbus.localhost:4701` | as Service Bus |
| Event Grid topic, namespace | `{name}.{region}-1.eventgrid.nimbus.localhost:4701` | access key, shared access signature or Bearer |
| Event Grid MQTT | `{namespace}.{region}-1.ts.eventgrid.nimbus.localhost`, port 8883 (TLS), or `:4701/mqtt` | client certificate or Entra token; permission bindings decide |
| Container App | `{app}.{envlabel}.{region}.containerapps.nimbus.localhost:4701` | none — proxied to your container |
| Function App | `{app}.azurewebsites.nimbus.localhost:4701` | none — proxied to the Functions host |
| Web App | `{app}.azurewebsites.nimbus.localhost:4701` | none — proxied to your container, or to your code in App Service's image |
| Kudu (deploy) | `{app}.scm.azurewebsites.nimbus.localhost:4701` | none |
| Log Analytics | `{logAnalyticsResourceId}/v1/workspaces/{id}/query` | Bearer; KQL subset |

## AWS

Across ten services. Routing is by the **SigV4 credential
scope**, not the URL — every Query service POSTs to `/`.

| Type | |
|---|---|
| `AWS::Account` | hook |
| `AWS::DynamoDB::Table` | hook |
| `AWS::EC2::CustomerGateway` | hook |
| `AWS::EC2::EIP` | hook |
| `AWS::EC2::Instance` | **runs** |
| `AWS::EC2::InternetGateway` | hook |
| `AWS::EC2::KeyPair` | hook |
| `AWS::EC2::NatGateway` | hook |
| `AWS::EC2::NetworkAcl` | hook |
| `AWS::EC2::RouteTable` | hook |
| `AWS::EC2::SecurityGroup` | hook |
| `AWS::EC2::Subnet` | hook |
| `AWS::EC2::VPCPeeringConnection` | hook |
| `AWS::EC2::Volume` | **runs** on a virtual machine |
| `AWS::EC2::VPC` | hook |
| `AWS::EC2::VPNConnection` | **runs** |
| `AWS::EC2::VPNGateway` | hook |
| `AWS::EKS::AccessEntry` | hook |
| `AWS::EKS::Addon` | **runs** |
| `AWS::EKS::Cluster` | **runs** |
| `AWS::EKS::FargateProfile` | **runs** |
| `AWS::EKS::Nodegroup` | **runs** |
| `AWS::IAM::Group` | hook |
| `AWS::IAM::InstanceProfile` | hook |
| `AWS::IAM::OIDCProvider` | hook |
| `AWS::IAM::Policy` | hook |
| `AWS::IAM::Role` | hook |
| `AWS::IAM::User` | hook |
| `AWS::IAM::VirtualMFADevice` | hook |
| `AWS::Lambda::Alias` | hook |
| `AWS::Lambda::EventSourceMapping` | **runs** |
| `AWS::Lambda::Function` | **runs** |
| `AWS::Lambda::LayerVersion` | hook |
| `AWS::Lambda::Version` | **runs** |
| `AWS::Logs::LogGroup` | hook |
| `AWS::Organizations::Account` | hook |
| `AWS::Organizations::Organization` | hook |
| `AWS::Organizations::OrganizationalUnit` | hook |
| `AWS::Organizations::Policy` | hook |
| `AWS::Organizations::Root` | hook |
| `AWS::S3::Bucket` | hook |
| `AWS::SQS::Queue` | hook |

### AWS services and what they answer

| Service | Scope field | Shape | Notes |
|---|---|---|---|
| STS | `sts` | Query / XML | `GetCallerIdentity` needs no permission, by design |
| EC2 | `ec2` | Query / XML | `<Response><Errors>` envelope, `RequestID` not `RequestId` |
| IAM | `iam` | Query / XML | `<member>` lists, policies URL-encoded, one not-found code |
| Organizations | `organizations` | JSON 1.1 | accounts, units and service control policies; the first account is the management account |
| S3 | `s3` (or unsigned) | REST / XML | **path-style**, so no TLS and no DNS needed |
| Lambda | `lambda` | REST / JSON | versioned per operation, not per service |
| DynamoDB | `dynamodb` | JSON 1.0 | action in `X-Amz-Target`; every error is 400 |
| SQS | `sqs` | JSON 1.0 | standard queues; action in `X-Amz-Target`. The older Query form is refused |
| CloudWatch Logs | `logs` | JSON 1.1 | lowerCamelCase fields, unlike DynamoDB's TitleCase |
| EKS | `eks` | REST / JSON | plus per-cluster TokenReview and SubjectAccessReview webhooks the cluster calls back on |

## Google Cloud

A resource's id **is its self link**, so ids embed the port.

| Type | |
|---|---|
| `cloudresourcemanager.googleapis.com/Project` | hook |
| `compute.googleapis.com/Address` | hook |
| `compute.googleapis.com/Disk` | **runs** on a virtual machine |
| `compute.googleapis.com/ExternalVpnGateway` | hook |
| `compute.googleapis.com/Firewall` | hook |
| `compute.googleapis.com/GlobalAddress` | hook |
| `compute.googleapis.com/Instance` | **runs** |
| `compute.googleapis.com/Network` | hook |
| `compute.googleapis.com/Route` | hook |
| `compute.googleapis.com/Router` | hook |
| `compute.googleapis.com/Subnetwork` | hook |
| `compute.googleapis.com/VpnGateway` | hook |
| `compute.googleapis.com/VpnTunnel` | hook |
| `cloudfunctions.googleapis.com/Function` | **runs** |
| `cloudkms.googleapis.com/CryptoKey` | hook |
| `cloudkms.googleapis.com/KeyRing` | hook |
| `container.googleapis.com/Cluster` | **runs** |
| `container.googleapis.com/NodePool` | **runs** |
| `iam.googleapis.com/ServiceAccount` | hook |
| `iam.googleapis.com/WorkloadIdentityPool` | hook |
| `iam.googleapis.com/WorkloadIdentityPoolProvider` | hook |
| `pubsub.googleapis.com/Snapshot` | hook |
| `pubsub.googleapis.com/Subscription` | hook |
| `pubsub.googleapis.com/Topic` | hook |
| `run.googleapis.com/Execution` | **runs** |
| `run.googleapis.com/Job` | hook |
| `run.googleapis.com/Revision` | hook |
| `run.googleapis.com/Service` | **runs** |
| `storage.googleapis.com/Bucket` | hook |

### Endpoint overrides

The API version belongs to the **client**, not the service, and the two
clients disagree about the same service — so Nimbus routes a path with the
prefix and without it, and does not pretend there is a rule.

| Setting | Value |
|---|---|
| `compute_custom_endpoint` | `http://localhost:4703/compute/v1/` |
| `storage_custom_endpoint` | `http://localhost:4703/storage/v1/` |
| `iam_custom_endpoint` | `http://localhost:4703/` (the client appends `v1/`) |
| `pubsub_custom_endpoint` | `http://localhost:4703/v1/` (gcloud wants the bare origin) |
| `cloud_run_v2_custom_endpoint` | `http://localhost:4703/v2/` |
| `cloudfunctions2_custom_endpoint` | `http://localhost:4703/v2/` (the same `/v2` Cloud Run uses; they are told apart by the collection) |
| `container_custom_endpoint` | `http://localhost:4703/` |
| `resource_manager_custom_endpoint` | `http://localhost:4703/v1/` |
| `kms_custom_endpoint` | `http://localhost:4703/v1/` |
| `iam_beta_custom_endpoint` | `http://localhost:4703/v1/` (workload identity pools) |

## Kubernetes

Clusters are **real k3s**, one container per node, for AKS, EKS and GKE
alike. A watcher mirrors workloads into the store as `Nimbus.Kubernetes/*`
so the visualizer's Kubernetes view works for all three with no per-cloud
code. Every namespace is mirrored. `kube-system`, `kube-public` and
`kube-node-lease` are what the cluster runs for itself, so they are left out
of the graph, the feed and the counts until "system namespaces" is ticked.

## What is deliberately not modelled

Stated so you can tell "not built" from "built and broken":

| Not modelled | Why |
|---|---|
| SNS, Secrets Manager, Firestore, Bigtable | nobody has needed them yet; a call is refused, naming the service, and shown in the activity feed |
| `uniqueString()` matching Azure's | the algorithm is unpublished; Nimbus is deterministic but different |
| A DNS server (`nimbus dns`) | unnecessary — nested `*.localhost` resolves to loopback on macOS and Windows with nothing installed |
| Load balancing | Rules, routes and gateways decide which instances reach each other and the internet, on all three clouds. Azure's load balancers, application gateways and Traffic Manager are kept and pass nothing on; AWS's load balancers are refused |
