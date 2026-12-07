# More than one database per project (EXC-946, P7)

Flag FEATURE_MULTI_DATABASE, off. This page is the build plan; the PRs below land in order.

Sources: knowledge branch exc-764-plan, plans/exc-764-project-container.md section 4a (namespaces), section 7 P7/P7a, ADR 0047, DECISIONS-2026-11-30.md (owner answers 12-01).
Found on main (1ce2cb11): P1-P6 and P4b part 1 (the native-container migration, #786) merged. **P4b part 2, the route that adds a database to a container (`POST /api/projects/{prj}/databases`, EXC-943), is not built.** PR3 builds the service it needs, PR5 the route. One database per container is enforced by storage.ErrProjectHasDatabase (store.go:167, pg_instances_no_database.go:82, provisioning_database.go:241). A database-less stub that gets its database is built into the stub's own namespace (IntoExistingNamespace = true, set only by the stub fill in provisioning_database.go); since PR3 every other database of a container gets a namespace of its own. Fence today: k8s/client.go (default-deny, isolation policy), app_egress_policy.go (appOwnDatabaseRule), namespace_quota.go. No FEATURE_MULTI_DATABASE exists yet.

The written plan details only P7a; it says "5 PRs" without naming them. Proposed split below (my split, to confirm).

## PR1 (P7a-1) k8s namespace fence, no behaviour change while flag off
RED: TestDatabaseNamespaceCarriesContainerLabel, TestDatabaseNamespaceHasDefaultDenyAndIsolation, TestDatabaseNamespacesCannotReachEachOther, TestDatabaseIngressAdmitsOnlySameContainerAppPods, TestAppEgressSelectsDatabasesByContainerLabel, TestAppOfProjectACannotReachDatabaseOfProjectB, TestAppEgressToOwnDatabaseSurvivesDeniedRanges (AIO, real Cilium, not run in unit CI).
GREEN: label excalibase.io/container=<prj-id> on every project and database namespace; CreateDatabaseNamespace (<orgId>-<dbId>) with default-deny + isolation + one ingress allow; appOwnDatabaseRule by namespace label; a database namespace uses the counts-only quota. The quota-kind switch when the last database leaves a namespace (TestQuotaKindSwitchesWhenLastDatabaseLeavesNamespace) moves to PR3 with teardown.
REFACTOR: one namespace-policy builder.

## PR2 flag, admission, budget across namespaces
RED: TestSecondDatabaseRefusedWhileFlagOff (409 as today), TestSecondDatabaseOverBudgetRefused, TestSecondDatabaseWithinBudgetAdmitted, TestPausedDatabaseReleasesBudgetForSecond, TestBudgetEnforcedAcrossNamespaces, TestConcurrentSecondDatabasesRaceUnderOrgLock, TestAddDatabaseReusesStubId, flag wiring tests (dark_features, compose env, chart value).
GREEN: FEATURE_MULTI_DATABASE in config/features; store admits 2nd+ database under the org lock through admitInsert; budget sums reserved sizes over every database of the org.

## PR3 lifecycle across namespaces
RED: TestSecondDatabaseGetsOwnNamespace, TestFailedSecondDatabaseRemovesOnlyItsNamespace, TestDeleteDatabaseKeepsAppsNamespaceAndStorageObjects, TestDeleteContainerRemovesEveryNamespace, TestSuspensionAndAbuseHoldCoverEveryNamespace, TestAppDatabaseUrlUsesDatabaseNamespace, TestFunctionsRuntimeOfDb2RunsInDb2Namespace, TestWatcherOfDb2RunsInDb2Namespace, CdcEventsOfDb2NotDeliveredToDb1Subscriber.
GREEN: rollback/teardown per database namespace; suspend/pause/credit-zero/abuse loops iterate all namespaces of the container; app env host from database namespace.

## PR4 single-host
RED: TestPreflightChecksDockerAddressPools, TestDatabaseNetworkPerDatabase, TestAppJoinsOnlyOwnProjectNetworks, JourneyFunctionsOfDb2CannotReachDb1, multi-database-journey.sh.
GREEN: <databaseId>-net per database, project apps network, labels, host-firewall.sh fence, default-address-pools check.

## PR5 surfaces
API (add-database route accepts a second database when flag on, list shows all), MCP tools, Studio (project page lists databases, add button behind flag), chart values + single-host env + docs/OPERATOR.md, e2e journeys on k3d and single-host.

## Decisions (answered)
1. No cap on the number of databases per project (owner, 11-27: a plan is a CPU/RAM budget). PR2 must refuse a database whose minimum size does not fit the remaining budget and test it (TestSecondDatabaseBelowMinimumSizeRefused).
2. PR 1 is the k8s fence.

## Risks to watch (no cap added)
- Namespaces, per-namespace quota objects, policies, DB edge ports and public addresses grow with the database count even at minimum size. Watch namespace count per node and the DB edge port range once the flag is on.
- Existing project namespaces carry no excalibase.io/container label, and provisioning may not relabel a namespace (the binding admission policy trusts excalibase.io/type because of that). New container and database namespaces are labelled at creation (CreateContainerNamespace, CreateDatabaseNamespace). Relabelling a legacy namespace needs a namespace-update grant plus a ValidatingAdmissionPolicy that allows exactly one change (add excalibase.io/container where absent, immutable once set), proved by a chart/AIO test. That is a PR3 item; until then the legacy same-namespace rule is the only one.

## Gaps the build must close (assigned)
- PR3: tunnel apps. tunnelPolicySpec (app_tunnel_egress.go) has no container rule.
- PR3: DocumentDB gateway port 10260 in the database ingress fence and in the app egress.
- PR3: per-database policies in a database namespace: db_public_ingress.go, the IPv6 address (#769), isolate (#765), and the HAProxy DB edge backends and egress.
- PR3: backups and PITR per namespace: barman credentials, paths, the restore target namespace.
- PR3: engine routing: engine, svc-graphql, schema handler, document browser and MCP must resolve a database's own namespace.
- PR3: network meter attribution by namespace.
- PR3, before any caller lands: a real-Cilium k3d test, TestAppEgressToOwnDatabaseSurvivesDeniedRanges.
- PR3: legacy relabelling, as above.
- Previews: a preview app (excalibase.io/preview label, EXC-660) is excluded from both the ingress fence and the app egress rule.

## PR2 as built
- Store: `InsertContainerDatabase` (under the org lock; ACTIVE container of the org; a database-less stub is filled and its id answered; a second database needs `more`; budget admitted across every namespace through `admitInsert`/`recordChoices`).
- Flag `FEATURE_MULTI_DATABASE` (off). Boot refuses it on until PR 3 builds the namespace lifecycle; PR 3 removes `CheckMultiDatabase`.
- No route calls the store method yet: the container add-database route (EXC-943, P4b) passes `more` from the flag.
- Follow-up chart PR in excalibase-service: `features.multiDatabase` to `FEATURE_MULTI_DATABASE`.

## PR3 as built, part 1 (the build)
PR3 is split in three, because the caller it assumed (the P4b route) did not exist.
- **3a (this part): a database added to a container is built in its own namespace.** `service.AddContainerDatabase` (and `...InBackground`): the container must be ACTIVE (unknown, closing and non-`prj-` ids are one not-found), the org not suspended; the row is admitted by `InsertContainerDatabase` with `more` from the flag, under a lease taken before the row commits. The database is a row of its own with the namespace `<orgId>-<databaseId>`, made by `CreateDatabaseNamespace` (provisioners: `ProvisioningRequest.ContainerID`). A failed build rolls back and deletes only that namespace, and the add is settled as the next point says. A FAILED row stays only when the reason cannot be written on the container; a retry of it makes the namespace fenced again (`databaseNamespaceContainer`, read before anything is written; unreadable or unwired containers fail the retry). Deleting the database removes its row and namespace and nothing of its siblings. A container that still holds its database-less stub gets its database in the stub through the stub's own add (`AddDatabase`), in the stub's namespace.
- As the P4b text says: a failed add writes `add_failure_reason` on the container and then removes the database, leaving the container without it (`settleFailedContainerAdd`); an add cut short by a restart is settled the same way at the next start and then every 5 minutes (`RecoverInterruptedContainerAdds`, run by `RunContainerAddRecovery`). The database is recorded under the caller, not the container's owner.
- The store's stub-fill branch of `InsertContainerDatabase` is not used by the service: a stub is filled through its own lease. An add that meets a stub only inside the transaction writes nothing and is told to try again.
- No route calls the service yet, and boot still refuses the flag.
- **3c (next):** apps reach every database of their container (env resolver, egress rule, legacy relabel), the fence gaps listed above, the real-Cilium test, then `CheckMultiDatabase` goes (single host stays refused until PR4).

## PR3 as built, part 2 (teardown)
- **The first database of a legacy project goes last.** Its namespace is the project's own, where the project's apps run, and its delete removes that namespace. While the project holds another database that is not itself scheduled or being deleted, deleting or scheduling it is refused with 409 `ErrDatabaseHoldsProjectApps` ("delete the project's other databases first").
- **The store decides.** The refusal is made in the transaction that writes PENDING_DELETION, the deletion's record (`update`: the PAUSING its pause starts with, or `pause_reason = deletion` on a row already PAUSED or on an upgrade left open), or DELETING (`BeginDeletion`), under the org lock an add takes, so an add and a delete always see one another (`pg_apps_namespace_guard.go`). The service asks first only to answer early. `InsertContainerDatabase` in turn refuses (`ErrProjectDeleting`) while the project's own database is scheduled, being deleted, or recorded for a deletion (`pause_reason = deletion` on PAUSING, PAUSED or UPGRADING). The record is written before the apps stop and the sites go offline (`PauseService.PauseForDeletion`, `stopOpenUpgradeForDeletion`), so a database added just before it gets the DELETE refused with nothing stopped; apps that then fail to stop put the row back as it was.
- **Siblings on their way out do not hold it.** The first database may be scheduled (and stopped for it) once every sibling is PENDING_DELETION or being deleted, but its teardown starts (`BeginDeletion`, due or at once) only once every sibling's teardown has started (DELETING or BACKUPS_PENDING_DELETE): a sibling only scheduled can still be cancelled. Cancelling a sibling is refused, under the org lock, while the first is being deleted; the cancel checks that guard (`CheckDeletionCancel`) before it restarts the function runtime or routes the sites. When the due sweep is refused for a sibling, it writes the sibling's id on the first database's row (`deletion_held_by`, `deletionHeldBy` in the API, shown in the Studio's Danger Zone) and leaves it scheduled; a later pass deletes it once it is free. Starting the teardown or cancelling it clears the mark, and a cancel also clears `pause_reason = deletion`, so the project takes adds again.
- **Order.** The due sweep and the org revoke cascade walk `domain.DependantsFirst` through `DeletionOrder`: replicas, then every database before the one in its container's own namespace, then the newest first. Creation times come from the server's clock and may be missing, so the namespace decides, and one pass clears a project.
- **Not built:** the plan's "remove the first database, keep the apps" (`TestRemoveLegacyFirstDatabaseDeletesEveryObjectKeepsApps`). Apps are still keyed by that database's id, so they could not be reached once its row is gone. It needs container-level app routes (EXC-943) first.
- **A database in its own namespace never drives its legacy container.** On Kubernetes `mirrorContainer` copies name, status and deletion times only from the database that lives in the container's namespace, and never writes the namespace. Without this, a second database left alone in the container would rename the project's namespace to its own, and a retry would then rebuild its namespace without the fence. On a single host nothing changes: the row's namespace is its container name, rewritten after the insert, and the container follows it.
- **Deleting a project with databases** stays as it is: `DELETE /api/projects/{prj}` takes an empty project only, so each database is deleted first and removes its own namespace (`TestDeleteContainerRemovesEveryNamespace` pins that nothing is left). A native project has no apps namespace yet (nothing calls `CreateContainerNamespace`), so there is no namespace of the project itself to remove.
- **Suspension and credit pause** work per database row and already reach every database of a container, whatever its namespace (`TestSuspensionAndCreditPauseCoverEveryDatabaseOfAContainer`). Idle pause, pause and resume are per row too. No loop needed a change.
- **Quota switch** (`TestQuotaKindSwitchesWhenLastDatabaseLeavesNamespace`): not built and not needed yet. A namespace only outlives its database when the first database is removed while apps stay, which is refused above.
