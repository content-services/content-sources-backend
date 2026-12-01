# Lightwell Lens — local development

Lens lives in `lightwell-experience-frontend` (routes `/lightwell/lens`) on top of `content-sources-backend` `coverage_reports`.

## Testing Lens locally

1. `make compose-up`
2. `make run`
3. Seed the local catalog: `./scripts/create_lightwell_repo.sh`
4. Start RustFS and create an S3 bucket: `python3 ./scripts/content_sources_rustfs.py start --service lightwell`. Pass the `--docker` flag if your setup requires Docker instead of Podman.
5. Upload a manifest via the API or via the UI. You can use `./scripts/fixtures/lightwell_coverage_manifest.csv` or your own `.csv`, `requirements.txt`, `pom.xml`, or SBOM.

   - **Via the API:**

     ```bash
     curl -X POST http://localhost:8000/api/content-sources/v1.0/coverage_reports/ \
       -H "x-rh-identity: $RH_IDENTITY" \
       -F file=@"./scripts/fixtures/lightwell_coverage_manifest.csv" \
       -F catalog_source=db
     ```

   - **Via the UI:**

     Start your fork of `lightwell-experience-frontend` with `yarn local` and open `/lightwell/lens` to upload a manifest.
6. View the generated report via the API or via the UI. 

     - **Via the API:**

       ```bash
       curl -X GET http://localhost:8000/api/content-sources/v1.0/coverage_reports/<coverage_report_uuid> \
       -H "x-rh-identity: $RH_IDENTITY"
       ```

    - **Via the UI:**

      After uploading and analysis completes, the browser will navigate to the generated report automatically. You can also visit `/lightwell/lens/<coverage_report_uuid>` in the browser to view previously generated reports.