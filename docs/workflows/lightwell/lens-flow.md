# Lightwell Lens

## The flow today

Today, Lens performs a one-time coverage analysis.

The user submits a list of packages (via an SBOM, requirements.txt, pom.xml, or a CSV with a list of package URLs), and Lens stores and analyzes it against the current Lightwell catalog.

The completed report is displayed at a link that can be accessed anytime by the original uploader, but is not shown on future visits to the Lens landing page.

```mermaid
flowchart TD
    Start(User accesses Lens) --> Select["User selects file"]
    Select --> Submit["Submit the file for analysis"]
    Submit --> Store["Store file in S3 (expires after 90 days)"]
    Store --> Queue["Queue initial analysis task"]
    Queue --> Parse["Parse file"]
    Parse --> Match["Match packages against current Lightwell catalog"]
    Match --> Result{"Analysis succeeds?"}

    Result -->|"No"| Failed["Show error and re-upload option"]
    Failed --> Select

    Result -->|"Yes"| Save["Save completed report"]
    Save --> Report(["Display completed report"])

     %% ── Styling ──
    style Start fill:#cce5ff,stroke:#004085,color:#004085
    style Select fill:#cce5ff,stroke:#004085,color:#004085

    %% Lens processing steps
    style Submit fill:#e2e3e5,stroke:#6c757d,color:#343a40
    style Store fill:#e2e3e5,stroke:#6c757d,color:#343a40
    style Queue fill:#e2e3e5,stroke:#6c757d,color:#343a40
    style Parse fill:#e2e3e5,stroke:#6c757d,color:#343a40
    style Match fill:#e2e3e5,stroke:#6c757d,color:#343a40
    style Save fill:#e2e3e5,stroke:#6c757d,color:#343a40

    %% Decision
    style Result fill:#e2d9f3,stroke:#6f42c1,color:#432874

    %% Outcomes
    style Failed fill:#f8d7da,stroke:#dc3545,color:#721c24
    style Save fill:#d4edda,stroke:#28a745,color:#155724
    style Report fill:#d4edda,stroke:#28a745,color:#155724
```

## The future flow (with recurring coverage analysis and notifications)

The future flow adds opt-in recurring coverage analysis and notifications on coverage improvements.

After the initial report succeeds, if tracking was requested, tracking is enabled and the upload is displayed in a table on the Lens landing page. This upload is a link to the latest report.

Recurring analyses reuse the stored package identities from the latest successful report rather than from the original uploaded file. If the package match status is unchanged, only the timestamp of the last analysis is updated. If the status has changed, a new report is saved.

If the notification threshold is reached, a notification is sent to the original uploader.

If tracking is disabled, the report history is retained and the upload is removed from the table on the landing page. Re-enabling tracking requires a new upload.

```mermaid
flowchart TD
    Start(User accesses Lens) --> Select["User selects file"]
    Select --> Submit["Submit the file for analysis"]
    Submit --> Store["Store file in S3 (retained for 90 days)"]
    Store --> RequestTracking{"Tracking requested?"}
    RequestTracking --> |"Yes"| SetTrackingState["Create pending tracking state"]
    SetTrackingState --> Queue["Queue initial analysis task"]
    RequestTracking --> |"No"| Queue
    Queue --> Parse["Parse file"]
    Parse --> Match["Match packages against current Lightwell catalog"]
    Match --> Result{"Analysis succeeds?"}
    Result -->|"Yes"| Save["Save completed report"]
    Save --> Report(["Display completed report"])
    Result -->|"No"| Failed["Show error and re-upload option"]
    Failed --> Select
    Report --> TrackingRequested{"Tracking requested?"}
    TrackingRequested --> |"Yes"| Activate["Tracking enabled and notification checkpoint initialized"]
    TrackingRequested --> |"No"| Done(["One-time analysis complete"])
    Activate --> Tracked(["Display upload in tracked uploads"])

    %% ── Recurring analysis ──
    Tracked --> Trigger["Scheduled recurring analysis"]
    Trigger --> Load["Load stored package identities from the latest successful report"]
    Load --> Recheck["Match stored packages against current Lightwell catalog"]
    Recheck --> Status{"Did package match status change?"}
    Status -->|"Yes"| NewReport["Save new report and update last_report reference"]
    Status -->|"No"| Analyzed["Update last_analyzed_at without saving a new report"]
    Analyzed --> Trigger
    NewReport --> Threshold{"Has covered package count increased by at least 25% since the last notification?"}
    Threshold -->|"Yes"| Notify(["Send notification"])
    Threshold -->|"No"| Trigger
    Notify --> AdvanceCheckpoint["Update notification checkpoint"]
    AdvanceCheckpoint --> Trigger

    %% ── Stop tracking ──
    Tracked --> Stop["User disables tracking"]
    Stop --> Disabled["Disable tracking and retain report history"]
    Disabled -. "Re-upload required to track again" .-> Select

%% ── Styling ──

%% User-facing actions
classDef userAction fill:#cce5ff,stroke:#004085,color:#004085
class Start,Select,Stop userAction

%% Lens processing steps
classDef processing fill:#e2e3e5,stroke:#6c757d,color:#343a40
class Submit,Store,SetTrackingState,Queue,Parse,Match,Save,Activate,Trigger,Load,Recheck,Analyzed,Disabled,NewReport,AdvanceCheckpoint processing

%% Decisions
classDef decision fill:#e2d9f3,stroke:#6f42c1,color:#432874
class Result,RequestTracking,TrackingRequested,Status,Threshold decision

%% Error path
classDef error fill:#f8d7da,stroke:#dc3545,color:#721c24
class Failed error

%% Successful outcomes
classDef success fill:#d4edda,stroke:#28a745,color:#155724
class Done,Tracked,Report,Notify success
```