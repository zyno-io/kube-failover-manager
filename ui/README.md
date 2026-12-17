# KFM console UI

A Vue 3, TypeScript, and Vite console for Kube Failover Manager. The deployment model serves the compiled SPA and the
versioned `/api/v1` API from the same HTTPS origin. The console supports Cloudflare Access assertions and native OIDC sessions.
Sign-out uses `POST /api/v1/session/logout`. Native OIDC revokes the local session immediately.
Cloudflare Access also returns the same-origin `/cdn-cgi/access/logout` location for the browser to follow.

The KFM OpenAPI contract generates the TypeScript client through `@zyno-io/openapi-client-codegen`.
`typecheck`, `build`, and `test` regenerate the client first.

## Commands

| Command | What it does |
| --- | --- |
| `npm ci` | Install the locked dependencies on Node 26. |
| `npm run codegen` | Regenerate the client from `../api/console/openapi.yaml`. |
| `npm run dev` | Vite dev server on `:5173`. `/api` is proxied to `KFM_CONSOLE_API_URL` (default `http://127.0.0.1:8080`). |
| `npm run dev:demo` | Dev server with the **local demo transport** and no proxy at all. |
| `npm run typecheck` | Codegen, then `vue-tsc --noEmit`. |
| `npm run build` | Codegen, typecheck, then the normal build to `dist/`. |
| `npm run build:demo` | Same, in demo mode, to `dist-demo/`. |
| `npm test` | Codegen, then the Vitest suite. |

## Normal mode and demo mode

- **Normal mode** (`dev`, `build`) uses the generated client against the relative API. If it cannot reach the API the UI
  says so and marks anything on screen as stale. It never falls back to sample data. The demo transport is not in the bundle.
- **Demo mode** (`dev:demo`, `build:demo`) is chosen only by `--mode demo`. It answers the same calls with the same DTOs from
  an in-memory simulation (`src/demo/`) and shows a "Local demo" banner. It reaches no network. Use the banner's
  controls to view as a read-only account, simulate a coordinator outage, or reset.

## Layout

- `src/main.ts` boots: pick transport, install Vue Foundation, router, start the session poller, mount.
- `src/routes.ts` routes: inventory `/`, service `/services/:namespace/:name`, timeline `.../operations`, operation `.../operations/:operationId`.
- `src/api/` the `ConsoleTransport` interface, the generated-client implementation (`real.ts`) and error model.
- `src/composables/usePoller.ts` visible-tab polling (10 s idle, 2 s in a transition), backoff, focus refresh, stale marking.
- `src/composables/switchover.ts` the submission rules for both modes: one submission at a time, one request UUID per intent (target and mode) kept
  through an unknown outcome and looked up (never re-sent), 412 forces a refresh and reconfirmation.
- `src/lib/modes.ts` per-target mode eligibility (`plannedTargets`, `emergencyTargets`) and recovery-point validation.
- `src/composables/recoveryApproval.ts` the emergency approval rules: approval needs a separate confirmation bound to the
  exact point, durable position, data-loss disclosure (a required nonempty string, shown verbatim) and operation
  revision, and it binds to this route's operation ID and Emergency mode; any change clears it; 412, 428 or a point
  mismatch waits for a newer read; an unknown outcome is read back, never re-sent. An accepted approval is shown as
  not yet applied until the operation reports `approvedAt`.
- `src/components/ActionJobStatus.vue` and `src/components/ActionLogPanel.vue` a Job action's pods, container images
  and states, and its on-demand container logs (see below). `src/lib/jobs.ts` maps container states and log errors.
- `src/demo/` the demo transport, only in demo builds.

## Job actions and logs

An action that runs a Kubernetes Job reports the Job name, its pods and each container's image and state. Waiting
reasons such as `ContainerCreating`, `ErrImagePull` and `ImagePullBackOff` are shown as reported, with a plain-language
hint. The server lists pods only for the live operation; finished operations keep the Job name and a Grafana link
(`job.grafanaLogsUrl`) for historical logs. Older actions without an `id` or `job` render as before.

Container logs are never fetched in the background. An Operator opens a container's log panel explicitly; only then does
the console call `readActionLogs`, re-reading the bounded snapshot every few seconds while the container runs and once
more when it terminates. Closing the panel, the pod disappearing from the operation, a 404 from the server, or leaving
the page stops polling and aborts the read in flight. Output is rendered as plain text, never as HTML.

## Switchover modes

The service reports which modes each target allows. The console offers only those. A planned-only profile (no
`emergencyTargets`) keeps the simple planned flow. When Emergency is eligible, the operator must pick the mode; nothing
is preselected. The mode is part of the request, its readback and the operation display. Planned and Emergency share the
same exclusive operation slot, service revision and request-ID rules.

Emergency eligibility requires the coordinator at the recovery site, local publication and a clear operation slot,
including peer-alias catch-up state. It does not depend on the source API or source site readiness.

An Emergency operation fences the source, records a recovery point and waits. Approval is a separate operator action on
the operation page (`POST .../operations/{operationId}/recovery-approval`, `If-Match` = operation revision). The live
HTTP adapter that maps it to the controller's `spec.emergencyApproval` is specified in the OpenAPI contract and built
separately; only the demo transport implements it here.
- `src/styles/thinpost.scss`, `src/theme.ts`, `src/components/AppShell.vue` adapted from Thinpost (see below).

## Attribution

The design tokens, base primitives, theme handling and top-bar layout are adapted from Thinpost, Copyright (c) 2026 Signal24 LLC
dba Zyno Consulting, used under the MIT License. See [`THINPOST-LICENSE`](THINPOST-LICENSE). Ported files carry a header saying so.


### Native OIDC deployment

Set `KFM_CONSOLE_ORIGIN` to the private HTTPS origin. Register
`<origin>/api/v1/session/callback` as the provider's web redirect URI. Configure
`KFM_OIDC_ISSUER`, `KFM_OIDC_CLIENT_ID`, and `KFM_OIDC_CLIENT_SECRET`, and supply
space-separated group IDs in `KFM_OIDC_OPERATOR_GROUPS` and/or
`KFM_OIDC_VIEWER_GROUPS`. The provider must put the user's group IDs in the
verified ID token. Unmapped users are denied. Operators can submit changes and
view runbook YAML. Viewers can inspect service state and operation history.

Use one console replica for native OIDC. Sessions are held in process memory
for up to one hour or until the ID token expires. A restart signs users out.
Terminate HTTPS at a trusted ingress. Endpoint access and operator permissions
remain separate from the controller's Kubernetes RBAC.
