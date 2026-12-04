# Copr Build Ingestion

## Overview

Copr is a build system that publishes its build results into Pulp. Whenever a build finishes, Copr sends a build end event over Kafka.
Content Sources listens for these events and turns each successful build into a snapshot, so RHEL customers can use Copr content as a partner repository.

In short: **Copr builds and publishes the content, Content Sources snapshots and serves it.**

This document covers how ingestion works. For running it locally or against the IT-managed Kafka instance, see [Testing Copr Ingestion](testing-copr-ingestion.md).

## The Copr Ecosystem

### What Copr Is

[Copr](https://docs.copr.fedorainfracloud.org/user_documentation.html) is Fedora's community build system. Users submit sources, and Copr builds RPMs and serves them as yum repositories.

The terms used in the rest of this doc:

- **Project** — where builds happen, named `<owner>/<project>`. The owner is a user or a group; group names start with `@`, e.g. `@nvidia/cuda`.
- **Chroot** — a build target, named `<distro>-<version>-<arch>`, e.g., `rhel-9-x86_64` or `fedora-43-aarch64`. The distro can contain dashes (`centos-stream-9-x86_64`).
- **Build** — one run of a project's sources. It has one build ID and runs once in every chroot the project enables. Each chroot succeeds or fails on its own.
- **Repository** — Copr keeps one repository per project per chroot. Each build adds to it, so the latest version also contains everything earlier builds produced.

### Build End Events

Copr sends a build end event for every chroot a build finishes in, not once per build.
So a build for three chroots produces three events. They share the build ID and differ only by chroot (and possibly status).

Copr sends other events too, such as build start, but Content Sources only handles build end events for now and skips other types.

### Copr on Pulp and packages.redhat.com

- Copr is [migrating its build results to Pulp](https://fedora-copr.github.io/posts/migrating-copr-results-to-pulp), project by project.
- For Red Hat, Copr is moving onto `packages.redhat.com`. Its Pulp domain (`clients.pulp.copr_domain`) is the one Content Sources reads from.
- The events come through the IT Managed Kafka instance for now, and through the Hybrid Cloud Console (HCC) Kafka once Copr is onboarded there.

### Copr as a Partner

The [partner repositories program](https://redhat.gitlab.io/partner-repositories/docs/) delivers partner and layered-product software to RHEL customers through Red Hat infrastructure. Copr is one of the partners.

In Content Sources, partner repositories are upload repositories marked with `partner = true`. Their published snapshots are visible to every org. See [Partner Repository Publishing](https://github.com/content-services/content-sources-frontend/blob/main/docs/domain/partner-repos.md) for how publishing works.

## Our Role in the Pipeline

### Who Owns What in Pulp

Repository → Repository Version → Publication (generated yum metadata) → Distribution (URL path serving a publication).

```
Copr repository
  └─ repository versions
       └─ publications
            ↑ referenced by
       Content Sources distributions
```

- **Copr** owns the repository, adds a repository version for each build, and publishes each version.
- **Content Sources** only creates a distribution for each snapshot, pointing at Copr's publication. It never syncs Copr content or creates publications for it.

### Ingestion Flow

1. **Copr** finishes a build in a chroot, adds a repository version, publishes it, and sends a build end event with the publication href.
2. **copr-ingest consumer** (runs in the `service` deployment, next to the API):
   - Decodes and validates the event.
   - Skips other event types, failed builds, unsupported chroots, and invalid messages.
   - Enqueues a `create-partner-snapshot` task for the Copr org (`clients.pulp.copr_org_id`). The task's request ID is the event ID, so one search in the logs finds both.
3. **create-partner-snapshot task** (runs in the task workers):
   - Resolves the Copr org's Pulp domain and looks it up in Pulp, creating it only if it's missing (e.g., locally), see [Org ID and Pulp Domain](#org-id-and-pulp-domain).
   - Reads the publication from Pulp to get the Copr repository href and the repository version.
   - Finds the repository for the Copr repository href, or creates it.
   - Stops if a snapshot already exists for that repository version, so a duplicate event doesn't create a second snapshot.
   - Creates the snapshot: reuses Copr's publication and creates a distribution at `<repoUUID>/<snapshotIdent>`.
   - Stores the Copr build ID on the snapshot.

### Org ID and Pulp Domain

Copr content belongs to one org ID and one Pulp domain:

- **Pulp domain** — Copr creates it and builds into it. The task creates it only if it's missing (locally and in tests).
- **Org ID** — owns the Copr repositories. With content guards enabled, their content is served only to requests carrying this org ID.

The build end events don't carry either value yet, so both are set globally in config, per environment. Later, each partner gets its own org ID and domain, sent in the event.

### Example

Say a `@nvidia/cuda` build runs in `rhel-9-x86_64`, `rhel-9-aarch64`, and `fedora-43-x86_64`, and Copr sends three build end events with the same build ID:

- `rhel-9-x86_64` → snapshot in the repository `@nvidia/cuda for RHEL 9 x86_64` (created on the first build).
- `rhel-9-aarch64` → snapshot in the repository `@nvidia/cuda for RHEL 9 aarch64`.
- `fedora-43-x86_64` → skipped, Fedora chroots aren't supported.

After a second build, one of those repositories looks like this (package versions are illustrative):

```
owner:   @nvidia
project: cuda                     (project ID: @nvidia/cuda)

repository: @nvidia/cuda for RHEL 9 x86_64      ← chroot rhel-9-x86_64
  ├─ version 1 (build 1001) → snapshot 1
  │    ├─ nvidia-driver-580.65.06-1.el9.x86_64.rpm
  │    └─ cuda-toolkit-13-0-13.0.0-1.el9.x86_64.rpm
  └─ version 2 (build 1006) → snapshot 2
       ├─ (everything from version 1)
       └─ nvidia-driver-580.82.07-1.el9.x86_64.rpm
```

Each build adds a repository version, and Content Sources creates one snapshot per version. Builds add to the repository, so version 2 still has the RPMs from version 1. Build 1001 also creates a snapshot in `@nvidia/cuda for RHEL 9 aarch64`, so the same build ID ends up on one snapshot in each chroot's repository.

## Consumer Rules

### Supported Chroots

A chroot is supported when its distro is listed in `CoprChrootDistros` and Content Sources supports its version and architecture.

- Only `rhel` is listed for now, so `rhel-9-x86_64` is supported, while `epel-9-x86_64` and `fedora-43-aarch64` are skipped.
- To support another distro, add it to `CoprChrootDistros`, e.g., `"epel": "EPEL"`.

### Repository Names

- Format: `<owner>/<project> for <Distro> <version> <arch>`, e.g., `@nvidia/cuda for RHEL 9 aarch64`.
- Names are unique per org and at most 255 characters. A longer name makes the message invalid, so it's skipped.
- The owner is part of the name, because project names are only unique per owner, so two owners can have a project of the same name. It's needed only while all partners share one org; once each partner has its own org, the org identifies the partner and the owner could be dropped from the name.

## Key DB Fields

Repositories:

- `repository_configurations.org_id` — `clients.pulp.copr_org_id` (default `-5`) for every Copr repository. The Copr org owns them, not the customer orgs that use them.
- `repository_configurations.origin` — `upload`, because partner repositories are upload repositories. `partner` isn't set for Copr repositories yet.
- `repository_configurations.copr_project_id` — the Copr project the repository belongs to, `<owner>/<project>` (e.g., `@nvidia/cuda`). A project builds for several chroots, so several repositories share the same project ID.
- `repository_configurations.copr_repository_href` — the Pulp repository Copr builds into for one project and chroot. It stays the same across builds, so it tells which of our repositories a build end event belongs to. Unique, and only set on Copr repositories.

Snapshots:

- `snapshots.copr_build_id` — the Copr build that produced the snapshot's content. One build runs in several chroots, so the same build ID appears on one snapshot in each chroot's repository.

## Configuration

- `copr_ingest.enabled` — turns the consumer on (default `false`). It runs as the `copr-ingest` option of `content-sources`.
- `copr_ingest.topic` — the Kafka topic with the build end events (default `copr.build.events`).
- `copr_ingest.consumer_group_id` — the Kafka consumer group (default `content-sources-copr`).
- `copr_ingest.kafka_cluster` — which Kafka cluster the consumer connects to: `clowder` (default) or `it_managed`. One at a time, never both.
- `it_kafka.bootstrap.servers` / `it_kafka.sasl.username` / `it_kafka.sasl.password` — the IT-managed cluster. All three are required when `kafka_cluster` is `it_managed`; if any is missing the consumer logs an error and doesn't start, rather than falling back to the Clowder cluster, which doesn't carry the topic. The rest of the process keeps running.
- `it_kafka.sasl.mechanism` (default `SCRAM-SHA-512`), `it_kafka.sasl.protocol` (default `SASL_SSL`), `it_kafka.capath` (default empty — the IT brokers present a publicly trusted chain, so the system trust store is used; only set this for the local dev broker).
- `clients.pulp.copr_domain` — the Copr Pulp domain (default `cs-partner`). Copr creates it; Content Sources creates it only if it's missing.
- `clients.pulp.copr_org_id` — the org that owns the Copr repositories (default `-5`). The content guard checks this org ID, so it goes together with `copr_domain`.

Both are set in the deployment template through the `CLIENTS_PULP_COPR_DOMAIN` and `CLIENTS_PULP_COPR_ORG_ID` parameters, see [Org ID and Pulp Domain](#org-id-and-pulp-domain).

### Kafka Setup

The consumer connects to exactly one cluster, chosen by `copr_ingest.kafka_cluster`. The default is `clowder`, so the IT path is opt-in. Only the connection and the authentication differ between the two: either cluster accepts both message formats, and the handler, the metrics, and the snapshot task are shared verbatim.

- Structured-mode CloudEvents, as other HCC services send. A message is a CloudEvent if it has the `specversion` attribute. The other required attributes (`id`, `source`, `type`) are then validated, so an incomplete CloudEvent is skipped as an invalid CloudEvent.
- Raw messages, as Copr's MsgBusKafka publishes them (`backend/copr_backend/msgbus.py` in fedora-copr/copr): the record value is the build data JSON (the Fedora message body), and the event type is in the Kafka record header `topic`, e.g. `copr.build.end`. Raw messages have no ID, so the request ID is `copr-build-<build>-<chroot>`, e.g. `copr-build-1001-rhel-9-x86_64`.

Messages in neither format are skipped as invalid.

#### HCC (Clowder) cluster — `kafka_cluster: clowder`

It reads from our own cluster, with the shared `kafka` brokers and auth settings (from Clowder in the deployments), and Clowder provisions the `COPR_INGEST_TOPIC` topic there.

This assumes Copr is onboarded to HCC Kafka. Copr currently publishes to the IT-managed instance instead, so on this cluster the consumer receives no events today.

#### IT-managed cluster — `kafka_cluster: it_managed`

The build events will come from IT Managed Kafka. Clowder binds a ClowdApp to a single Kafka cluster, so this one is configured entirely outside Clowder, from `it_kafka.*` or the matching `IT_KAFKA_*` environment variables.

- **Credentials are required.** With no brokers, username or password the consumer logs `copr-ingest: unusable kafka cluster` and doesn't start. It deliberately does **not** fall back to the Clowder cluster, which doesn't carry the topic — falling back would look like success and silently process nothing.
- **Clowder topic-name translation is turned off** for this cluster, via `kafka.WithoutTopicTranslation()`. `${COPR_INGEST_TOPIC}` is in our ClowdApp's `kafkaTopics`, so Clowder renames it in ephemeral and stage environments. That renaming is correct for the HCC cluster and wrong for IT's, where the literal topic name is the real one. Same config key, opposite handling.
- **Leave `${COPR_INGEST_TOPIC}` in `kafkaTopics`.** The `clowder` path still needs Clowder to provision it. Don't add a second entry for the IT cluster's topic — Clowder would try to provision and rename a topic it doesn't own.

#### Trying either cluster

The compose broker exposes a SASL_SSL listener that exercises the IT path without VPN or real credentials. For that, for the fixtures, and for connecting to the real IT instance, see [Testing Copr Ingestion](testing-copr-ingestion.md).

## Metrics

The consumer's metrics are served on the `instrumentation` metrics endpoint (`metrics.path` on `metrics.port`).

- `content_sources_copr_build_end_events_total{outcome}`: build end events by ingest outcome:
  - `enqueued`: a snapshot task was enqueued.
  - `invalid`: skipped, because of the message content (e.g., an invalid CloudEvent, a raw message without a `topic` header, missing fields, a malformed chroot that isn't `<distro>-<version>-<arch>`, or a repository name longer than 255 characters).
  - `failed`: skipped, because handling a valid message failed (e.g., the task enqueue failed after retries).

Expected skips aren't counted in `content_sources_copr_build_end_events_total`: other event types, failed builds, and unsupported chroots are only logged at debug level.

A message that is consumed again because the session ended while handling it isn't counted until it's handled.
