// One of every Google Cloud type.

import { all, google as g, sleep, until, upload, zip } from "./lib.mjs";

const pj = "projects/nimbus-local", K = `/compute/v1/${pj}`, R = `${K}/regions/us-central1`, Z = `${K}/zones/us-central1-a`, L = `${pj}/locations/us-central1`;
const net = async () => {
  await g("POST", `${K}/global/networks`, { name: "core", autoCreateSubnetworks: false });
  await g("POST", `${R}/subnetworks`, { name: "apps", network: "global/networks/core", ipCidrRange: "10.80.0.0/20" });
  await all(g("POST", `${K}/global/firewalls`, { name: "allow-web", network: "global/networks/core", allowed: [{ IPProtocol: "tcp", ports: ["80"] }], sourceRanges: ["0.0.0.0/0"] }), g("POST", `${K}/global/routes`, { name: "to-net", network: "global/networks/core", destRange: "0.0.0.0/0", priority: 900, nextHopGateway: "global/gateways/default-internet-gateway" }), g("POST", `${R}/routers`, { name: "rt", network: "global/networks/core", bgp: { asn: 64514 } }), g("POST", `${R}/addresses`, { name: "web-ip" }), g("POST", `${K}/global/addresses`, { name: "front-ip" }),
    g("POST", `${R}/vpnGateways`, { name: "office", network: "global/networks/core" }), g("POST", `${K}/global/externalVpnGateways`, { name: "on-prem", redundancyType: "SINGLE_IP_INTERNALLY_REDUNDANT", interfaces: [{ id: 0, ipAddress: "203.0.113.30" }] }), g("POST", `${Z}/disks`, { name: "disk-gmap", sizeGb: "1" }));
  await all(g("POST", `${R}/vpnTunnels`, { name: "office-1", vpnGateway: `${pj}/regions/us-central1/vpnGateways/office`, vpnGatewayInterface: 0, peerExternalGateway: `${pj}/global/externalVpnGateways/on-prem`, peerExternalGatewayInterface: 0, router: `${pj}/regions/us-central1/routers/rt`, sharedSecret: "map-test-1", ikeVersion: 2 }),
    g("POST", `${Z}/instances`, { name: "web-gmap", machineType: "zones/us-central1-a/machineTypes/e2-micro", disks: [{ boot: true, initializeParams: { sourceImage: "projects/debian-cloud/global/images/family/debian-12" } }, { source: `${pj}/zones/us-central1-a/disks/disk-gmap`, deviceName: "data" }], networkInterfaces: [{ subnetwork: `${pj}/regions/us-central1/subnetworks/apps` }], serviceAccounts: [{ email: "app@nimbus-local.iam.gserviceaccount.com", scopes: ["https://www.googleapis.com/auth/cloud-platform"] }] }));
  await until("the instance", () => g("GET", `${Z}/instances/web-gmap`), (r) => r.status === "RUNNING", 120);
};
const other = async () => {
  await all(g("PUT", `/v1/${pj}/topics/orders-g`, {}), g("PUT", `/v1/${pj}/topics/dead-g`, {}), g("POST", `/storage/v1/b?project=nimbus-local`, { name: "map-gdocs" }), g("POST", `/v1/${L}/keyRings?keyRingId=ring`, {}), g("POST", `/v1/${pj}/locations/global/workloadIdentityPools?workloadIdentityPoolId=ci-lab`, { displayName: "ci" }));
  await all(g("PUT", `/v1/${pj}/subscriptions/orders-pull`, { topic: `${pj}/topics/orders-g`, deadLetterPolicy: { deadLetterTopic: `${pj}/topics/dead-g`, maxDeliveryAttempts: 5 } }).then(() => g("PUT", `/v1/${pj}/snapshots/snap1`, { subscription: `${pj}/subscriptions/orders-pull` })), g("POST", `/v1/${L}/keyRings/ring/cryptoKeys?cryptoKeyId=k1`, { purpose: "ENCRYPT_DECRYPT" }), g("POST", `/v1/${pj}/locations/global/workloadIdentityPools/ci-lab/providers?workloadIdentityPoolProviderId=github`, { oidc: { issuerUri: "https://token.actions.example.com" }, attributeMapping: { "google.subject": "assertion.sub" } }));
};
const run = async () => {
  await all(g("POST", `/v2/${L}/services?serviceId=web-run`, { template: { serviceAccount: "app@nimbus-local.iam.gserviceaccount.com", containers: [{ image: "nginx:alpine", ports: [{ containerPort: 80 }] }] } }).then(() => until("the service", () => g("GET", `/v2/${L}/services/web-run`), (r) => r.terminalCondition?.state === "CONDITION_SUCCEEDED")),
    g("POST", `/v2/${L}/jobs?jobId=batch`, { template: { template: { containers: [{ image: "alpine:3.20", command: ["true"] }] } } }).then(async () => { await sleep(500); await g("POST", `/v2/${L}/jobs/batch:run`, {}); }),
    (async () => { // a function whose framework is a few lines of our own, so nothing is downloaded
      const src = zip({ "main.py": "def hello(request):\n    return 'hi'\n", "functions_framework/__init__.py": "", "functions_framework/__main__.py": "import os\nfrom http.server import *\nclass H(BaseHTTPRequestHandler):\n    def do_GET(s):\n        s.send_response(200); s.end_headers(); s.wfile.write(b'hi')\n    do_POST = do_GET\nHTTPServer(('', int(os.environ.get('PORT', 8080))), H).serve_forever()\n" });
      await g("POST", `/storage/v1/b?project=nimbus-local`, { name: "map-src" }); await upload("/upload/storage/v1/b/map-src/o?uploadType=media&name=f.zip", src);
      await g("POST", `/v2/${L}/functions?functionId=hello-fn`, { environment: "GEN_2", buildConfig: { runtime: "python311", entryPoint: "hello", source: { storageSource: { bucket: "map-src", object: "f.zip" } } }, serviceConfig: { availableMemory: "256M" } });
      await until("the function", () => g("GET", `/v2/${L}/functions/hello-fn`), (r) => (r.state === "FAILED" ? new Error("FAILED") : r.state === "ACTIVE" && Boolean(r.serviceConfig?.uri)));
    })());
};
const gke = async () => { const C = `/v1/${L}/clusters`; await g("POST", C, { cluster: { name: "gke-map", initialNodeCount: 1, network: `${pj}/global/networks/core`, subnetwork: `${pj}/regions/us-central1/subnetworks/apps` } }); await until("the GKE cluster", () => g("GET", `${C}/gke-map`), (r) => (r.status === "ERROR" ? new Error("ERROR") : r.status === "RUNNING"), 420); };

export async function gcp() {
  await g("POST", `/v1/${pj}/serviceAccounts`, { accountId: "app", serviceAccount: { displayName: "app" } });
  await all(net().then(gke), other(), run());
}
