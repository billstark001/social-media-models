import os
import tempfile
import threading
import unittest

from smp_bindings.simulation import is_simulation_finished, run_simulation, run_simulations
from smp_bindings.storage import validate_storage_ready
from smp_bindings.trajectory import TrajectoryReader
from smp_bindings.domain import parse_metadata

SMP_BINARY = os.environ.get("SMP_TEST_BINARY", "")


@unittest.skipUnless(
    bool(SMP_BINARY) and os.path.isfile(SMP_BINARY),
    "set SMP_TEST_BINARY to run integration tests",
)
class SimulationBindingsTest(unittest.TestCase):

  def test_persistent_runner_decodes_shared_json_progress(self):
    metadata = parse_metadata({
        "UniqueName": "json-progress",
        "DynamicsType": "HK",
        "HKParams": {
            "Tolerance": 0.45,
            "Influence": 0.05,
            "RewiringRate": 0.05,
            "RepostRate": 0.0,
        },
        "NodeCount": 20,
        "NodeFollowCount": 5,
        "MaxSimulationStep": 4,
    })
    with tempfile.TemporaryDirectory() as base_path:
      name = run_simulation(
          SMP_BINARY,
          base_path,
          metadata,
          False,
          threading.Lock(),
      )
      self.assertEqual(name, "json-progress")
      self.assertEqual(metadata.RNG.Algorithm, "pcg64-dxsm-v1")
      self.assertTrue(is_simulation_finished(base_path, metadata))
      trajectory = TrajectoryReader(os.path.join(base_path, name))
      self.assertEqual(str(trajectory.channel("opinions").dtype), "float32")
      self.assertEqual(str(trajectory.channel("agent_opinion_sums").dtype), "float16")
      receipt = validate_storage_ready(SMP_BINARY, base_path, name)
      os.remove(os.path.join(base_path, ".smp-storage", name, "storage-ready.json"))
      # A historical logical finish without storage readiness is reopened,
      # finalized, and returned rather than silently skipped as safe.
      completed = run_simulations(SMP_BINARY, base_path, [metadata], max_concurrent=1, show_progress=False)
      self.assertEqual(completed, [name])
      resealed = validate_storage_ready(SMP_BINARY, base_path, name)
      self.assertEqual(receipt["main_sha256"], resealed["main_sha256"])
      self.assertEqual(receipt["step"], resealed["step"])


if __name__ == "__main__":
  unittest.main()
