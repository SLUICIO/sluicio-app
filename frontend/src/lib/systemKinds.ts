// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The known "system" kinds a service can be flagged as. The kind drives the
// label/icon in the Systems view + the System badge, and (later) which built-in
// monitoring template applies. "" = a system with no specific kind; "other" is
// the explicit catch-all.

export const SYSTEM_KINDS: { value: string; label: string }[] = [
  { value: "rabbitmq", label: "RabbitMQ" },
  { value: "activemq", label: "ActiveMQ" },
  { value: "artemis", label: "ActiveMQ Artemis" },
  { value: "azure-servicebus", label: "Azure Service Bus" },
  { value: "kafka", label: "Apache Kafka" },
  { value: "confluent-kafka", label: "Confluent Kafka" },
  { value: "nats", label: "NATS" },
  // A Pulsar broker is scraped (pulsar_*) or exports OTLP itself
  // (pulsar.broker.*); the two name every metric differently, so each has
  // its own kind and checks.
  { value: "pulsar", label: "Apache Pulsar" },
  { value: "pulsar-otel", label: "Apache Pulsar (OpenTelemetry)" },
  { value: "debezium", label: "Debezium" },
  { value: "krakend", label: "KrakenD API Gateway" },
  { value: "wso2-apim", label: "WSO2 API Manager" },
  // kgateway is two processes, so two kinds: the gateway proxy in the
  // traffic path, and the control plane that configures it.
  { value: "kgateway", label: "kgateway" },
  { value: "kgateway-controller", label: "kgateway control plane" },
  { value: "redis", label: "Redis" },
  { value: "sqlserver", label: "SQL Server" },
  { value: "postgresql", label: "PostgreSQL" },
  { value: "mysql", label: "MySQL" },
  { value: "cassandra", label: "Apache Cassandra" },
  { value: "mongodb", label: "MongoDB" },
  { value: "elasticsearch", label: "Elasticsearch" },
  { value: "paperless-ngx", label: "Paperless-ngx" },
  // One kind for every conformant distribution - k0s, k3s, RKE2, MicroK8s,
  // kubeadm, EKS, AKS, GKE, OpenShift. The checks read the Kubernetes API
  // and the kubelet, which all of them expose identically.
  { value: "kubernetes", label: "Kubernetes" },
  // The same cluster through kube-state-metrics (kube_*), which names
  // every metric differently from the Collector's own receivers (k8s.*).
  { value: "kube-state-metrics", label: "Kubernetes (kube-state-metrics)" },
  { value: "argocd", label: "Argo CD" },
  // Harbor's exporter knows how the components are doing; only the job
  // service knows that replications and scans fail.
  { value: "harbor", label: "Harbor" },
  { value: "harbor-jobservice", label: "Harbor job service" },
  { value: "cert-manager", label: "cert-manager" },
  { value: "kargo", label: "Kargo" },
  { value: "other", label: "Other" },
];

export function systemKindLabel(kind: string | undefined): string {
  if (!kind) return "System";
  return SYSTEM_KINDS.find((k) => k.value === kind)?.label ?? kind;
}

// Kinds that ship a built-in monitoring template (the apply-template endpoint
// creates its checks on the flagged service). Mirror of the backend catalog's
// System:true entries (system_templates.go). RabbitMQ/KrakenD are grounded in
// real metrics; the rest are grounded in the receivers'/exporters' documented
// names — tune after applying.
export const TEMPLATE_KINDS = new Set([
  "rabbitmq",
  "artemis",
  "azure-servicebus",
  "krakend",
  "kafka",
  "confluent-kafka",
  "nats",
  "pulsar",
  "pulsar-otel",
  "postgresql",
  "mysql",
  "cassandra",
  "debezium",
  "wso2-apim",
  "kgateway",
  "kgateway-controller",
  "paperless-ngx",
  "kubernetes",
  "kube-state-metrics",
  "argocd",
  "harbor",
  "harbor-jobservice",
  "cert-manager",
  "kargo",
]);

export function hasSystemTemplate(kind: string | undefined): boolean {
  return !!kind && TEMPLATE_KINDS.has(kind);
}

// Service-type templates — applied to any service (not just flagged systems)
// via the general apply-template endpoint. Mirror of the backend catalog's
// non-system kinds; used by the manual picker. Auto-detection (the metric-name
// suggestions) returns its own labels, so this is only the fallback list.
export const SERVICE_TEMPLATE_KINDS: { value: string; label: string }[] = [
  { value: "otel-collector", label: "OpenTelemetry Collector" },
  { value: "alloy", label: "Grafana Alloy" },
  { value: "dotnet-service", label: ".NET service" },
  // A Camel application is a workload you run, not a system you scrape,
  // so it belongs here rather than in SYSTEM_KINDS - even though the
  // JVM usually hosts several integrations at once.
  { value: "camel", label: "Apache Camel" },
  { value: "node-red", label: "Node-RED" },
  { value: "airflow", label: "Apache Airflow" },
  // Airflow is four processes with almost disjoint metrics, so each one
  // that is worth watching gets its own type - a check belongs where its
  // metric exists.
  { value: "airflow-dag-processor", label: "Airflow DAG processor" },
  { value: "airflow-triggerer", label: "Airflow triggerer" },
  { value: "renovate", label: "Renovate" },
];

export function templateKindLabel(kind: string | undefined): string {
  if (!kind) return "service";
  return (
    SERVICE_TEMPLATE_KINDS.find((k) => k.value === kind)?.label ??
    SYSTEM_KINDS.find((k) => k.value === kind)?.label ??
    kind
  );
}
