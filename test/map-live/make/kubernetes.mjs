// What a cluster holds: a deployment with its pods and a service, in the AKS
// cluster that azure.mjs made. It is asked with the certificate of the
// cluster's own kubeconfig, so no kubectl is needed.

import { request } from "node:https";
import { arm, fails, resources, sub, until } from "./lib.mjs";

const field = (text, name) => (text.match(new RegExp(`${name}:\\s*"?([^\\s"]+)`)) || [])[1] || "";

export async function kubernetes() {
  const answer = await arm(`${sub}/resourceGroups/rg-map/providers/Microsoft.ContainerService/managedClusters/aks-map/listClusterAdminCredential`, {}, "POST"); if (!answer) return;
  const config = Buffer.from(answer.kubeconfigs[0].value, "base64").toString(), part = (name) => Buffer.from(field(config, name), "base64"), server = field(config, "server");
  const post = (path, body) => new Promise((ok) => {
    const q = request(server + path, { method: "POST", ca: part("certificate-authority-data"), cert: part("client-certificate-data"), key: part("client-key-data"), headers: { "Content-Type": "application/json" } }, (r) => { let t = ""; r.on("data", (d) => { t += d; }); r.on("end", () => { if (r.statusCode >= 400) fails.push(`${path}: ${r.statusCode} ${t.slice(0, 300)}`); ok(); }); });
    q.on("error", (e) => { fails.push(`${path}: ${e.message}`); ok(); }); q.end(JSON.stringify(body));
  });
  const labels = { app: "shop" };
  // The image that every node of k3s has already: it does nothing, and is small.
  await post("/apis/apps/v1/namespaces/default/deployments", { apiVersion: "apps/v1", kind: "Deployment", metadata: { name: "shop" }, spec: { replicas: 2, selector: { matchLabels: labels }, template: { metadata: { labels }, spec: { containers: [{ name: "pause", image: "rancher/mirrored-pause:3.6" }] } } } });
  await post("/api/v1/namespaces/default/services", { apiVersion: "v1", kind: "Service", metadata: { name: "shop" }, spec: { selector: labels, ports: [{ port: 80 }] } });
  await until("the pods on the map", resources, (l) => l.filter((r) => /kubernetes\/pods$/i.test(r.type) && r.name.startsWith("shop-")).length >= 2, 120);
}
