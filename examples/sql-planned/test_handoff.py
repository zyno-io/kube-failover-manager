import base64
import json
import subprocess
import unittest
from unittest.mock import MagicMock, call, patch

import handoff


class RunbookLoggingTests(unittest.TestCase):
    def test_only_structured_probe_results_are_forwarded(self):
        lines = "\n".join([
            "upstream error with secret-value",
            "KFM_SQL_PROBE attempt=1 outcome=timeout elapsed_ms=7000",
            "KFM_SQL_PROBE attempt=2 outcome=ok elapsed_ms=35 alias=writer.example:3306",
            "KFM_SQL_PROBE attempt=2 outcome=ok elapsed_ms=35 alias=secret-value!",
        ])
        with patch.object(handoff, "emit") as emit:
            handoff.relay_probe_events("fo", ["exec", "pod/probe", "--", "/probes/mysql-witness"], lines)
        self.assertEqual(emit.call_args_list, [
            call("attempt", "sql_probe", site="fo", attempt=1, outcome="timeout", elapsed_ms=7000, alias=None),
            call("attempt", "sql_probe", site="fo", attempt=2, outcome="ok", elapsed_ms=35, alias="writer.example:3306"),
        ])

    def test_wait_reports_retries_without_raw_error_text(self):
        check = MagicMock(side_effect=[handoff.CommandFailed("connection refused, secret-value"), True])
        with patch.object(handoff, "emit") as emit, patch.object(handoff.time, "sleep"):
            self.assertTrue(handoff.wait_for(check, "test_wait"))
        pending = next(event for event in emit.call_args_list if event.args[0] == "pending")
        self.assertEqual(pending.kwargs["last_error"], "connection_refused")
        self.assertNotIn("secret-value", str(emit.call_args_list))


class DatabaseHandoffTests(unittest.TestCase):
    def test_postgres_pooler_accepts_the_declared_certificate_lookup_role(self):
        role = "pooler.trusted.example"
        site = MagicMock()
        site.config = {"postgres": {"pooler": "pg-pooler", "poolerAuthRole": role}}
        spec = {"authQuery": "SELECT * FROM lookup($1)", "serverTLSSecret": {"name": "pooler-upstream"}}
        site.get.return_value = {"spec": {"pgbouncer": spec}}
        cluster = {"spec": {"postgresql": {"pg_hba": [f"hostssl postgres {role} all cert"]}}}
        self.assertEqual(handoff.pg_pooler_auth_role(site, cluster), role)

        spec["parameters"] = {"auth_user": "other_role"}
        with self.assertRaisesRegex(handoff.CheckFailed, "does not match"):
            handoff.pg_pooler_auth_role(site, cluster)

    def test_postgres_rejects_unconfigured_custom_pooler_before_changing_gates(self):
        source = MagicMock()
        source.config = {"postgres": {"pooler": "pg-pooler", "helmRelease": "pg"}}
        source.get.return_value = {"spec": {"pgbouncer": {"authQuery": "SELECT * FROM lookup($1)"}}}
        source.kubectl.return_value = "yes"
        standby = MagicMock(config=source.config)
        standby.kubectl.return_value = "yes"
        writer = {"recovery": False, "system": "123", "position": "0/FF", "timeline": 2}
        replica = dict(writer, recovery=True)
        primary_cluster = {"spec": {"replica": {"primary": "pri", "source": "fo"}}}
        standby_cluster = {"spec": {"replica": {"primary": "pri", "source": "pri"}}}
        roles = [(standby_cluster, "fo", replica), (primary_cluster, "pri", writer)]
        with patch.object(handoff, "pg_role", side_effect=roles):
            with self.assertRaisesRegex(handoff.CheckFailed, "requires a configured PgBouncer lookup role"):
                handoff.run_handoff("postgres", "handoff", source, standby)
        source.set_gate.assert_not_called()
        standby.set_gate.assert_not_called()

    def test_postgres_preflight_rejects_a_replica_on_another_timeline(self):
        primary = MagicMock()
        standby = MagicMock()
        a = {"spec": {"replica": {"primary": "pri", "source": "fo"}}}
        b = {"spec": {"replica": {"primary": "pri", "source": "pri"}}}
        writer = {"recovery": False, "system": "123", "position": "0/FF", "timeline": 2}
        replica = dict(writer, recovery=True, timeline=1)
        with patch.object(handoff, "pg_role", side_effect=[(b, "fo", replica), (a, "pri", writer)]):
            with self.assertRaisesRegex(RuntimeError, "outside the current writer timeline"):
                handoff.pg_preflight(primary, standby)

    def test_native_writer_probe_receives_the_expected_instance(self):
        mod = handoff.Site("fo", {"pxc": {"writerProbe": "my-probe",
                          "writerProbeCommand": ["/bin/bash", "/probes/mysql-witness"]}})
        marker = "a" * 32
        with patch.object(handoff.Site, "kubectl", return_value=marker) as cli:
            mod.app_writes("pxc", marker, "my-pxc")
        cli.assert_called_once_with("exec", "pod/my-probe", "--", "/bin/bash", "/probes/mysql-witness",
                                    "write", marker, "my-pxc", timeout=75)

    def test_postgres_waits_for_the_pooler_and_reuses_the_witness_marker(self):
        site = handoff.Site("fo", {"postgres": {"writerProbe": "my-probe"}})
        marker = "a" * 32
        with (patch.object(handoff.Site, "kubectl", side_effect=[
                  handoff.CommandFailed("pooler is reconnecting"),
                  marker,
              ]) as cli,
              patch.object(handoff.time, "sleep")):
            site.app_writes("postgres", marker, "pg-fo")
        command = call("exec", "pod/my-probe", "--", "python3", "/probes/probe.py",
                       "postgres", "writer", marker, "pg-fo", timeout=75)
        self.assertEqual(cli.call_args_list, [command, command])

    def test_unexpected_pg_token_does_not_promote_target(self):
        primary = MagicMock(key="pri")
        standby = MagicMock(key="fo")
        start = {"metadata": {"name": "pg-pri", "uid": "a"},
                 "spec": {"replica": {"primary": "pg-pri", "source": "pg-fo"}},
                 "status": {"demotionToken": "previous", "currentPrimary": "pg-pri-0"}}
        replica = {"metadata": {"name": "pg-fo", "uid": "b"},
                   "spec": {"replica": {"primary": "pg-pri", "source": "pg-pri"}}}
        writer_state = {"recovery": False, "system": "123", "position": "0/FF", "timeline": 1}
        replica_state = dict(writer_state, recovery=True)
        token = base64.b64encode(json.dumps({
            "latestCheckpointTimelineID": 1, "databaseSystemIdentifier": "456",
            "latestCheckpointREDOLocation": "0/110",
        }).encode()).decode()
        demoted = {
            "metadata": {"uid": "a"}, "spec": {"replica": {"primary": "pg-fo", "source": "pg-fo"}},
            "status": {"demotionToken": token},
        }
        primary.owner.side_effect = [start, demoted]

        def read(site):
            if site is primary:
                return start, "pg-pri", writer_state
            return replica, "pg-fo", replica_state

        with (patch.object(handoff, "pg_role", side_effect=read),
              patch.object(handoff, "pg_pooler_auth_role"),
              patch.object(handoff, "pg_drain"),
              patch.object(handoff, "wait_for", side_effect=lambda check, *_: check())):
            with self.assertRaisesRegex(RuntimeError, "another system ID"):
                handoff.pg_handoff(primary, standby)

        primary.publish_role.assert_called_once_with("postgres", {"primary": "pg-fo", "source": "pg-fo"})
        standby.publish_role.assert_not_called()

    def test_pg_promotes_after_verifying_the_fresh_checkpoint(self):
        primary = MagicMock(key="pri")
        standby = MagicMock(key="fo")
        start = {"metadata": {"name": "pg-pri", "uid": "a"},
                 "spec": {"replica": {"primary": "pg-pri", "source": "pg-fo"}},
                 "status": {"demotionToken": "previous", "currentPrimary": "pg-pri-0"}}
        replica = {"metadata": {"name": "pg-fo", "uid": "b"},
                   "spec": {"replica": {"primary": "pg-pri", "source": "pg-pri"}}}
        writer = {"recovery": False, "system": "123", "position": "0/FF", "timeline": 1}
        follower = dict(writer, recovery=True)
        token = base64.b64encode(json.dumps({
            "latestCheckpointTimelineID": 1, "databaseSystemIdentifier": "123",
            "latestCheckpointREDOLocation": "0/110",
        }).encode()).decode()
        demoted = {
            "metadata": {"uid": "a"}, "spec": {"replica": {"primary": "pg-fo", "source": "pg-fo"}},
            "status": {"demotionToken": token},
        }
        primary.owner.side_effect = [start, demoted]
        standby.owner.return_value = replica
        promoted_role = {"primary": "pg-fo", "source": "pg-pri", "promotionToken": token}
        promoted = dict(replica, spec={"replica": promoted_role})

        def read(site):
            if site is primary:
                return start, "pg-pri", follower if primary.publish_role.called else writer
            if standby.publish_role.called:
                return promoted, "pg-fo", dict(writer, timeline=2)
            return replica, "pg-fo", follower

        with (patch.object(handoff, "pg_role", side_effect=read),
              patch.object(handoff, "pg_pooler_auth_role"),
              patch.object(handoff, "pg_drain"),
              patch.object(handoff, "wait_for", side_effect=lambda check, *_: check()),
              patch.object(handoff, "pg_query") as query):
            handoff.pg_handoff(primary, standby)

        query.assert_called_once_with(primary, "pg-pri-0", "SELECT pg_switch_wal()")
        primary.publish_role.assert_called_once_with("postgres", {"primary": "pg-fo", "source": "pg-fo"})
        standby.publish_role.assert_called_once_with("postgres", promoted_role)

    def test_pg_rehearsal_restarts_with_saved_token_while_peer_is_unreachable(self):
        source = MagicMock(key="pri")
        standby = MagicMock(key="fo")
        record = {"operation": "op1", "token": "saved-token", "sourceAPIUnreachable": True}
        with (patch.object(handoff, "pg_checkpoint", return_value=(record, {})),
              patch.object(handoff, "pg_validate_token") as validate,
              patch.object(handoff, "pg_promote") as promote,
              patch.object(handoff, "pg_role", return_value=({}, "pri", {"recovery": True})),
              patch.object(handoff, "pg_save_checkpoint") as save):
            handoff.pg_rehearse_api_loss(source, standby, "op1")
        source.check_identity.assert_not_called()
        source.publish_role.assert_not_called()
        validate.assert_called_once_with(record, "saved-token")
        promote.assert_called_once_with(standby, record, "saved-token")
        save.assert_called_once_with(standby, dict(record, complete=True), record)

    def test_pg_rehearsal_cannot_replace_pending_operation(self):
        source = MagicMock(key="pri")
        standby = MagicMock(key="fo")
        with patch.object(handoff, "pg_checkpoint", return_value=({"operation": "op1"}, {})):
            with self.assertRaisesRegex(RuntimeError, "another PostgreSQL rehearsal is pending"):
                handoff.pg_rehearse_api_loss(source, standby, "op2")
        source.check_identity.assert_not_called()

    def test_pg_rehearsal_requires_arming_and_a_timeout(self):
        source = MagicMock()
        standby = MagicMock()
        record = {"operation": "op1"}
        annotations = {handoff.PG_API_LOSS_ARMED_ANNOTATION: "another"}
        values = {"metadata": {"annotations": annotations}}
        with patch.object(handoff, "pg_checkpoint", return_value=(record, values)):
            self.assertFalse(handoff.pg_rehearsal_armed(source, standby, record))
            source.check_identity.assert_not_called()
            annotations[handoff.PG_API_LOSS_ARMED_ANNOTATION] = "op1"
            self.assertFalse(handoff.pg_rehearsal_armed(source, standby, record))
            source.check_identity.side_effect = handoff.CommandFailed("forbidden")
            with self.assertRaises(handoff.CommandFailed):
                handoff.pg_rehearsal_armed(source, standby, record)
            source.check_identity.side_effect = subprocess.TimeoutExpired("kubectl", 4)
            self.assertTrue(handoff.pg_rehearsal_armed(source, standby, record))

    def test_pg_reverse_replay_refreshes_the_replica_checkpoint(self):
        source = MagicMock(config={"postgres": {"witnessDatabase": "pg_handoff_probe"}})
        target = MagicMock(config=source.config)
        old = {"status": {"currentPrimary": "pg-pri-0"}}
        new = {"status": {"currentPrimary": "pg-fo-0"}}
        writer = {"recovery": False, "system": "123", "timeline": 2}
        replica = dict(writer, recovery=True, timeline=1)
        marker = "a" * 32
        read = "SELECT marker FROM k8sfm_handoff_witness WHERE id=1"

        with (patch.object(handoff, "pg_role", side_effect=[
            (new, "pg-fo", writer),
            (old, "pg-pri", replica),
            (new, "pg-fo", dict(writer, timeline=3)),
            (old, "pg-pri", dict(replica, timeline=3)),
        ]),
              patch.object(handoff, "pg_query", side_effect=[marker, "", "", marker, ""]) as query,
              patch.object(handoff, "wait_for", side_effect=lambda check, *_: self.assertTrue(check()))):
            handoff.verify_reverse_replay("postgres", source, target, marker)

        self.assertEqual(query.call_args_list, [
            call(target, "pg-fo-0", read, "pg_handoff_probe"),
            call(target, "pg-fo-0", "CHECKPOINT"),
            call(target, "pg-fo-0", "SELECT pg_switch_wal()"),
            call(source, "pg-pri-0", read, "pg_handoff_probe"),
            call(source, "pg-pri-0", "CHECKPOINT"),
        ])

    def test_target_only_gtids_fail_pxc_preflight(self):
        primary = MagicMock(key="pri", config={"pxc": {}})
        standby = MagicMock(key="fo", config={"pxc": {}})
        with (patch.object(handoff, "pxc_members", side_effect=[["pri-0"], ["fo-0"]]),
              patch.object(handoff, "pxc_state", side_effect=[(True, "server:1-5"), (False, "server:1-4")]) as state,
              patch.object(handoff, "pxc_query", return_value="0")):
            with self.assertRaisesRegex(RuntimeError, "standby-only GTIDs"):
                handoff.pxc_preflight(primary, standby)
        self.assertEqual(state.call_args_list, [call(standby, "fo-0"), call(primary, "pri-0")])
        primary.set_gate.assert_not_called()
        standby.set_gate.assert_not_called()
        primary.publish_role.assert_not_called()
        standby.publish_role.assert_not_called()

    def test_percona_omits_false_channel_fields(self):
        configured = [{"name": "s24_staging_src", "isSource": False,
                       "configuration": {"ssl": True, "sslSkipVerify": False}}]
        live = [{"name": "s24_staging_src", "configuration": {"ssl": True}}]
        self.assertEqual(handoff.pxc_channel_shape(configured), handoff.pxc_channel_shape(live))
        live[0]["configuration"]["sslSkipVerify"] = True
        self.assertNotEqual(handoff.pxc_channel_shape(configured), handoff.pxc_channel_shape(live))

    def test_pxc_drain_checks_local_xa_state_with_wsrep_off(self):
        site = MagicMock(config={"pxc": {"preserveUsers": ["operator"]}})
        with patch.object(handoff, "pxc_query", side_effect=["", "0", "prepared-xid"]) as query:
            with self.assertRaisesRegex(RuntimeError, "prepared XA transactions"):
                handoff.pxc_drain(site, ["pxc-0"])
        self.assertEqual(query.call_args, call(site, "pxc-0", "SET SESSION wsrep_on=OFF; XA RECOVER"))

    def test_pxc_persists_source_fence_before_promoting(self):
        source = MagicMock(key="pri", config={"pxc": {
            "meshGateHost": "mysql-pri.db.svc.clusterset.local", "persistReplicaFence": True,
        }})
        standby = MagicMock(key="fo", config={"pxc": {"persistReplicaFence": True}})
        operations = MagicMock()
        operations.attach_mock(source, "source")
        operations.attach_mock(standby, "standby")
        primary = {"metadata": {"name": "mysql-pri"}}
        replica = {"metadata": {"name": "mysql-fo"}}

        def state(site, _member, *, require_super_readonly=False):
            if require_super_readonly:
                self.assertIs(site, source)
                self.assertTrue(source.publish_role.called)
            writable = site is standby and standby.publish_role.called
            return not writable, "server:1-5"

        def query(site, member, sql):
            if sql.startswith("SET "):
                operations.sql(site.key, member, sql)
            return "1\t1"

        with (patch.object(handoff, "pxc_preflight", return_value=(primary, replica, ["pri-0"], ["fo-0"])),
              patch.object(handoff, "channels", side_effect=[["write"], ["follow"]]),
              patch.object(handoff, "pxc_state", side_effect=state),
              patch.object(handoff, "pxc_query", side_effect=query),
              patch.object(handoff, "pxc_channels_match", return_value=True),
              patch.object(handoff, "disconnect_proxy"),
              patch.object(handoff, "pxc_drain"),
              patch.object(handoff, "wait_for", side_effect=lambda check, *_: self.assertTrue(check()))):
            handoff.pxc_handoff(source, standby)

        self.assertEqual(operations.mock_calls, [
            call.source.guard_gates("pxc", "closed"),
            call.standby.guard_gates("pxc", "closed", host="mysql-pri.db.svc.clusterset.local"),
            call.source.publish_role("pxc", ["follow"]),
            call.sql("pri", "pri-0", "SET GLOBAL super_read_only=ON"),
            call.source.kubectl("exec", "pod/pri-0", "-c", "pxc", "--",
                                 "touch", "/var/lib/mysql/.kfm-replica-fence"),
            call.standby.publish_role("pxc", ["write"]),
            call.standby.kubectl("exec", "pod/fo-0", "-c", "pxc", "--",
                                  "rm", "-f", "/var/lib/mysql/.kfm-replica-fence"),
        ])

    def test_delegated_values_are_patched_with_object_preconditions(self):
        site = handoff.Site("fo", {})
        configmap = {"metadata": {"name": "cnpg-role", "uid": "uid-a", "resourceVersion": "18"}}
        with patch.object(handoff.Site, "kubectl") as mock:
            site.change("configmap", configmap, "/data/values.yaml", "role")
        args = mock.call_args.args
        self.assertEqual(args[:5], ("patch", "configmap", "cnpg-role", "--type=json", "-p"))
        self.assertEqual(json.loads(args[-1]), [
            {"op": "test", "path": "/metadata/uid", "value": "uid-a"},
            {"op": "test", "path": "/metadata/resourceVersion", "value": "18"},
            {"op": "add", "path": "/data/values.yaml", "value": "role"},
        ])


if __name__ == "__main__":
    unittest.main()
