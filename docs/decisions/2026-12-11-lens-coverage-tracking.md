# Lens coverage tracking

Status: **proposed for review**.

## Problem

A Lens report shows how well the catalog covers an uploaded package list at the time of analysis. When the catalog gains coverage, the uploader has to submit the same file again to find out. Tracking lets the uploader follow that package list over time without uploading it again.

## Proposed approach

Each upload creates a **session**. The session identifies the package list being tracked; each **report** records one analysis of that list against the catalog.

| Stage | Behavior |
|---|---|
| Upload | Without an opt-in, the session is `disabled`. With an opt-in, it is `pending` until the first successful report has usable coverage metrics. It then becomes `active`. A failed initial analysis stays `pending`: it is neither scheduled nor shown in tracked uploads. |
| Recheck | Check each active session daily, with at most one check running per session. Use the package identities from the latest successful report, not the original file. Save a new report only if a package’s match status changes. A successful check with no change updates the last-analyzed time but keeps the existing report. |
| Stop | Stopping a pending or active session sets it to `disabled`. It keeps its reports, and a later completion cannot turn tracking back on. To track the file again, the user starts a new upload. |

**What counts as improvement?** A package is covered if it has an exact or partial match. The table and the notification answer different questions:

| Surface | Comparison | Rule |
|---|---|---|
| Tracked uploads | Has coverage improved **since upload**? | Show the latest coverage percentage. Mark the upload as improved only when its covered count exceeds the first report’s covered count. If that baseline is unknown, show no label. |
| Notification | Has coverage improved enough **since we last notified the uploader**? | Start the checkpoint at the first report’s covered count. On a daily check, notify if the gain is positive and at least **25% of the checkpoint**. From zero, the first positive count qualifies. Advance the checkpoint only after successful emission. |

For example, an upload starts at **30/50** covered. At **34/50**, the table shows **68% covered**, up four packages since upload. No notification is due: four more than 30 is a 13.3% relative increase. At **38/50**, the gain is eight over 30 (26.7%), so the uploader is notified. The notification checkpoint moves to 38; the table still compares against 30.

**API and access.** `POST /coverage_reports/` accepts `tracking_requested` (default `false`). The table requests `GET /coverage_report_sessions/?tracking_status=active` for the latest report per tracked upload. `PATCH /coverage_report_sessions/:uuid` with `{"tracking_enabled": false}` stops tracking. Requesting and stopping tracking both require the feature flag; when it is off, the UI hides the tracking controls and table. The uploader’s org and ownership rules apply, including the existing org-admin override.

## Rationale and tradeoffs

- **File retention doesn’t limit tracking.** Checks use stored package identities, so they can continue after the original upload expires from S3 under its separate 90-day retention policy.
- **Report history records match changes, not every catalog change.** For example, a partial match becoming exact creates a report but does not increase the covered count. A CVE-only change does not create a report. Historical reports remain accessible at their own URLs.
- **Stopping is not deleting.** Session and report history have no automatic expiry. Only an active session’s latest completed report is protected from deletion. If that report is deleted after tracking stops, Lens clears the latest-report pointer rather than promoting an older report. A session with other reports remains in the unfiltered list; a session with no reports stays in the database but is omitted from the list.

## Open questions

1. **Should the UI offer a history view?** The proposed tracked uploads table shows the latest report only; a separate view could use the existing report list.
2. **Should legacy reports get sessions?** No backfill is proposed for this increment. Older reports remain readable, but assigning sessions to reports without a recorded uploader would require an ownership policy.