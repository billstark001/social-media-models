import copy
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import tempfile
import threading
import unittest
from unittest import mock

from smp_bindings.domain import parse_metadata
from smp_bindings.simulation import run_simulation
from smp_bindings.storage import StorageReadyError, validate_storage_ready


class StorageReadyTest(unittest.TestCase):
  def setUp(self):
    self.temp = tempfile.TemporaryDirectory()
    self.addCleanup(self.temp.cleanup)
    self.root = Path(self.temp.name)
    self.binary = self.root / "smp.exe"
    self.binary.write_bytes(b"fixture producer identity")
    self.binary.chmod(0o755)
    self.base = self.root / "dataset"
    self.main = self.base / "run" / "events.db"
    self.main.parent.mkdir(parents=True)
    self.main.write_bytes(b"fixture already certified main bytes")
    self.path = self.base / ".smp-storage" / "run" / "storage-ready.json"
    self.path.parent.mkdir(parents=True)
    self.receipt = {
        "schema": "smp-storage-ready-v1", "path_base": "receipt",
        "run_directory": "../../run", "database": "../../run/events.db",
        "main_sha256": hashlib.sha256(self.main.read_bytes()).hexdigest(),
        "main_bytes": self.main.stat().st_size,
        "wal_sha256": "", "wal_bytes": 0,
        "producer_sha256": hashlib.sha256(self.binary.read_bytes()).hexdigest(),
        "data_version": 3, "step": 9, "stop_reason": "horizon",
        "simulation_complete": True, "storage_ready": True,
        "checkpoint": {"mode": "RESTART", "busy": 0, "log_frames": 15,
                       "checkpointed_frames": 15, "sqlite_version": "3.51.3",
                       "event_counts": {"events": 3, "rewiring_events": 1, "post_events": 2, "view_posts_events": 0}},
    }
    self.write_receipt(self.receipt)

  def write_receipt(self, receipt):
    self.path.write_text(json.dumps(receipt), encoding="utf-8")

  def test_owner_relative_receipt_survives_dataset_copy(self):
    self.assertEqual(validate_storage_ready(self.binary, self.base, "run", step=9, stop_reason="horizon"), self.receipt)
    moved = self.root / "renamed-dataset"
    shutil.copytree(self.base, moved)
    self.assertEqual(validate_storage_ready(self.binary, moved, "run"), self.receipt)
    self.assertEqual(self.path.read_text(), (moved / ".smp-storage" / "run" / "storage-ready.json").read_text())

  def test_rejects_incomplete_foreign_unpatched_and_busy_receipts(self):
    changes = [
        ("schema", "old-schema"), ("path_base", "cwd"),
        ("database", str(self.main.resolve())), ("database", "../../foreign/events.db"),
        ("database", "C:events.db"), ("database", "..\\..\\run\\events.db"),
        ("run_directory", "../../foreign"), ("step", True), ("step", -1),
        ("storage_ready", False), ("simulation_complete", False), ("stop_reason", "cancelled"),
        ("main_bytes", self.receipt["main_bytes"] + 1), ("main_sha256", "0" * 64),
        ("producer_sha256", "0" * 64),
    ]
    for key, value in changes:
      with self.subTest(key=key, value=value):
        candidate = copy.deepcopy(self.receipt)
        candidate[key] = value
        self.write_receipt(candidate)
        with self.assertRaises(StorageReadyError):
          validate_storage_ready(self.binary, self.base, "run")
    for key, value in [("mode", "PASSIVE"), ("busy", 1), ("busy", False), ("log_frames", -1),
                       ("checkpointed_frames", 14), ("sqlite_version", "3.51.2"), ("sqlite_version", "invalid")]:
      with self.subTest(checkpoint_key=key, value=value):
        candidate = copy.deepcopy(self.receipt)
        candidate["checkpoint"][key] = value
        self.write_receipt(candidate)
        with self.assertRaises(StorageReadyError):
          validate_storage_ready(self.binary, self.base, "run")

  def test_rejects_missing_receipt_changed_files_and_terminal_mismatch(self):
    with self.assertRaises(StorageReadyError):
      validate_storage_ready(self.binary, self.base, "run", step=8)
    with self.assertRaises(StorageReadyError):
      validate_storage_ready(self.binary, self.base, "run", stop_reason="halt")
    self.main.write_bytes(self.main.read_bytes() + b"changed")
    with self.assertRaises(StorageReadyError):
      validate_storage_ready(self.binary, self.base, "run")
    self.path.unlink()
    with self.assertRaises(StorageReadyError):
      validate_storage_ready(self.binary, self.base, "run")

  def test_accepts_later_patched_sqlite(self):
    self.receipt["checkpoint"]["sqlite_version"] = "3.52.0"
    self.write_receipt(self.receipt)
    validate_storage_ready(self.binary, self.base, "run")

  def test_retained_wal_may_be_removed_but_changes_revoke_readiness(self):
    wal = self.main.with_name("events.db-wal")
    wal.write_bytes(b"certified retained WAL bytes")
    with self.assertRaises(StorageReadyError):
      validate_storage_ready(self.binary, self.base, "run")
    self.receipt["wal_bytes"] = wal.stat().st_size
    self.receipt["wal_sha256"] = hashlib.sha256(wal.read_bytes()).hexdigest()
    self.write_receipt(self.receipt)
    validate_storage_ready(self.binary, self.base, "run")
    before = wal.stat()
    wal.write_bytes(b"X" + wal.read_bytes()[1:])
    os.utime(wal, ns=(before.st_atime_ns, before.st_mtime_ns))
    with self.assertRaises(StorageReadyError):
      validate_storage_ready(self.binary, self.base, "run")
    wal.unlink()
    validate_storage_ready(self.binary, self.base, "run")
    wal.touch()
    validate_storage_ready(self.binary, self.base, "run")

  def test_successful_legacy_process_without_ready_is_rejected(self):
    self.path.unlink()
    proc = mock.Mock()
    proc.stdout = io.StringIO('{"v":1,"id":"run","t":"done","s":9,"m":9,"r":"horizon"}\n')
    proc.stderr = io.StringIO("")
    proc.returncode = 0
    proc.wait.return_value = 0
    metadata = parse_metadata({"UniqueName": "run", "DynamicsType": "HK", "MaxSimulationStep": 9})
    with mock.patch("smp_bindings.simulation.subprocess.Popen", return_value=proc):
      with self.assertRaises(StorageReadyError):
        run_simulation(str(self.binary), str(self.base), metadata, False, threading.Lock())


if __name__ == "__main__":
  unittest.main()
