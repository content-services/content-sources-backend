
Jobs are simple commands that can be run in our stage and production environments.

To execute them:

1. Define the job in `./deployments/build/deployment.template.yaml` under `spec.jobs`.
2. Run `make deployment-generate` so `./deployments/deployment.yaml` stays in sync (do not edit it by hand).
3. Add a `ClowdJobInvocation` in `./deployments/jobs-stage.yaml` and `./deployments/jobs-prod.yaml`.

If a job needs to re-run, bump the `metadata.name` date suffix on the `ClowdJobInvocation`. The ClowdApp with the job name must be deployed before the invocation, or Clowder cannot find the job.

`./cmd/jobs/main.go` is utilized to run them.

## update-all-template-content

One-shot job that runs `update-template-content` for every non-deleted template. Command: `/jobs update-all-template-content [batch-size]`.

Used after changing values in `./deployments/deployment.yaml` (or related config) when existing templates need to be reconciled. Loads templates one org at a time, enqueues tasks, and waits for each batch to finish before enqueueing the next (default batch size 100) so the tasking system is not overwhelmed.

**Ordering:**
1. Merge/deploy the job definition (ClowdApp `update-all-template-content`).
2. Deploy the config change and wait for pods to roll.
3. Add a `ClowdJobInvocation` in `deployments/jobs-stage.yaml` or `deployments/jobs-prod.yaml` (bump the date suffix to re-run):

```yaml
  - apiVersion: cloud.redhat.com/v1alpha1
    kind: ClowdJobInvocation
    metadata:
      labels:
        app: content-sources-backend
      name: update-all-template-content-YYYY-MM-DD
    spec:
      appName: content-sources-backend
      jobs:
        - update-all-template-content
```

### Verification after invocation

- Job pod succeeds.
- Logs show `Found orgs with templates to refresh`, per-org/per-batch enqueue/wait messages, ending with `Finished update-all-template-content`.
- Spot-check that templates reflect the intended update.

## update-image-builder-guards

Backfills Image Builder TBR authorization on existing customer and RHEL composite
guards in every provisioned Content Sources domain, including the configured Copr
domain for partner snapshots. Repository and template distributions already
reference these guards, so neither distributions nor snapshots need to be
recreated. Public distributions are unchanged.

Configure `CLIENTS_PULP_IMAGE_BUILDER_USERNAME` for the environment, and deploy the
new guard code to all API and worker pods first. Older workers can remove the new
child when reconciling a composite.

```sh
go run ./cmd/jobs update-image-builder-guards
```

The job paginates all composites and selects `composite_guard` and
`rhel_composite_*`, including historical feature combinations. It preserves all
existing children, including the IT certificate guard, and skips composites
already containing the TBR child. Repeated runs also reconcile the TBR header
guard's configured identity.

The summary reports `composites_updated`, counting newly added memberships.
Header-filter changes are not included in that count.

Missing Pulp domains are reported and skipped. API failures or malformed/empty
managed composites produce a nonzero exit after processing the remaining domains.
Review the logs and rerun after resolving failures. Add a stage/prod invocation
only when credentials are configured and the deployment has completed.

## send-template-update-events

One-shot backfill. Command: `/jobs send-template-update-events`.

Loads every non-deleted template and publishes a `com.redhat.console.repositories.template-updated` CloudEvent to `platform.content-sources.template`. Current create, update, and delete events already emit the same event from the DAO; this job is only needed to backfill existing templates.

### Verification after invocation

**Content Sources job logs**

- Pod succeeds.
- `Found templates to process` `template_count` matches non-deleted templates.
- `Finished sending template-updated events` with `events_sent` equal to `total_templates` (or account for per-template fetch errors).

**Patch**

Patch listener consumes `platform.content-sources.template`. For each `template-created` or `template-updated` event, the existing template object is unchanged except for an added `advisory_ids` array: a sorted, deduplicated list of errata ids (`rpm_updaterecord.id`, the same strings as `GET /templates/{uuid}/advisories/ids`). No advisories is `"advisory_ids":[]`, never null. If `advisory_ids` is absent, the lookup failed and Patch should keep calling `GET /templates/{uuid}/advisories/ids`. `template-deleted` does not include `advisory_ids`. See [patchman-engine template flow](https://github.com/RedHatInsights/patchman-engine/blob/master/docs/md/architecture.md).

Spot-check Patch DB: a sampled template UUID exists in `template`, and `template_advisory` rows match that template's advisory IDs from Content Sources.

If `template_advisory_eval` is enabled on Patch, systems assigned to those templates may be re-evaluated; that is Patch behavior, not this job.
