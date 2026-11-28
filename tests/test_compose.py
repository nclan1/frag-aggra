"""Deployment contracts; needs Docker Compose, but not a running Docker daemon."""

import json
import os
from pathlib import Path
import subprocess
import unittest


ROOT = Path(__file__).resolve().parents[1]


def compose(*files):
    env = dict(os.environ, POSTGRES_PASSWORD="test_database", RABBITMQ_PASSWORD="test_queue")
    command = ["docker", "compose", "--env-file", os.devnull]
    for file in files:
        command.extend(["-f", file])
    return json.loads(subprocess.check_output(
        command + ["config", "--format", "json"], cwd=ROOT, env=env, stderr=subprocess.PIPE,
    ))


class ComposeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.config = compose("docker-compose.yml")

    def test_only_web_traffic_is_published(self):
        services = self.config["services"]
        for name in ("db", "rabbitmq", "api", "worker", "scraper"):
            self.assertFalse(services[name].get("ports"), name)
        ports = {(port["target"], str(port["published"]), port["protocol"])
                 for port in services["frontend"]["ports"]}
        self.assertEqual(ports, {(80, "80", "tcp"), (443, "443", "tcp"), (443, "443", "udp")})

    def test_every_service_recovers_and_bounds_logs(self):
        for name, service in self.config["services"].items():
            with self.subTest(service=name):
                self.assertEqual(service["restart"], "unless-stopped")
                self.assertEqual(service["logging"]["driver"], "local")
                self.assertIn("max-size", service["logging"]["options"])
                self.assertIn("max-file", service["logging"]["options"])

    def test_builds_use_an_existing_case_sensitive_dockerfile(self):
        for name in ("api", "worker", "scraper"):
            build = self.config["services"][name]["build"]
            self.assertIn(build["dockerfile"], os.listdir(build["context"]))

    def test_queue_and_certificate_state_use_persistent_volumes(self):
        services = self.config["services"]
        self.assertTrue(services["rabbitmq"]["hostname"])
        for name, targets in (("rabbitmq", {"/var/lib/rabbitmq"}), ("frontend", {"/data", "/config"})):
            mounts = {volume["target"]: volume for volume in services[name]["volumes"]}
            for target in targets:
                self.assertEqual(mounts[target]["type"], "volume")
                self.assertFalse(mounts[target].get("read_only", False))

    def test_local_override_binds_infrastructure_only_to_loopback(self):
        config = compose("docker-compose.yml", "docker-compose.local.yml")
        for name in ("db", "rabbitmq"):
            self.assertTrue(config["services"][name]["ports"])
            for port in config["services"][name]["ports"]:
                self.assertEqual(port["host_ip"], "127.0.0.1")


if __name__ == "__main__":
    unittest.main()
