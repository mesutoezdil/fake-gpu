"""Offline checks for the DRA chart and the standalone driver's post-renderer."""
import subprocess
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
CHART = ROOT / 'charts/fake-gpu/charts/k8s-gpu-dra-driver'


class ManifestTest(unittest.TestCase):
    def test_failed_remap_emits_no_resources(self):
        result = subprocess.run([ROOT / 'deploy/dra/sys-remap.sh'], text=True, capture_output=True, check=False,
                                input='kind: DaemonSet\nvolumes:\n  - name: dev\n    hostPath:\n      path: /sys\n')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, '')

    def test_mock_smi_mounts_over_the_drivers_copy(self):
        manifest = ('containers:\n  - volumeMounts:\n    - name: sys\n      mountPath: /sys\n'
                    'volumes:\n  - name: sys\n    hostPath:\n      path: /sys\n')

        def run(env):
            return subprocess.run([ROOT / 'deploy/dra/sys-remap.sh'], text=True, capture_output=True, check=True,
                                  input=manifest, env=env).stdout

        plain = run({})
        self.assertNotIn('mock-amd-smi', plain)
        out = run({'MOCK_SMI_AT': '/usr/lib64/libamd_smi.so.27'})
        self.assertIn('    - name: mock-amd-smi\n      mountPath: /usr/lib64/libamd_smi.so.27\n', out)
        self.assertIn('  - name: mock-amd-smi\n    hostPath:\n      path: /var/lib/fake-gpu/driver/usr/lib64/libamd_smi.so\n'
                      '      type: File\n', out)
        self.assertIn('    - name: mock-smi-state\n      mountPath: /var/lib/fake-gpu/smi\n', out)
        self.assertIn('  - name: mock-smi-state\n    hostPath:\n      path: /var/lib/fake-gpu/smi\n', out)

    def test_webhook_service_and_certificate_agree(self):
        name = 'a' * 63
        service = name[:55] + '-webhook'
        rendered = subprocess.check_output([
            'helm', 'template', 'driver', CHART, '-n', 'amd-gpu-dra', '--api-versions', 'resource.k8s.io/v1beta1',
            '--set', 'webhook.enabled=true,webhook.strategy.type=Recreate,fullnameOverride=' + name,
        ], text=True)
        self.assertIn(f'kind: Service\nmetadata:\n  name: {service}\n', rendered)
        self.assertIn(f'      name: {service}\n', rendered)
        self.assertIn(f'- {service}.amd-gpu-dra.svc\n', rendered)
        self.assertIn('strategy:\n    type: Recreate', rendered)

    def test_random_health_port_has_no_fixed_probe(self):
        rendered = subprocess.check_output([
            'helm', 'template', 'driver', CHART, '-n', 'amd-gpu-dra',
            '--set', 'deviceClass.create=false,kubeletPlugin.containers.plugin.healthcheckPort=0',
        ], text=True)
        self.assertIn('name: HEALTHCHECK_PORT\n          value: "0"', rendered)
        self.assertNotIn('livenessProbe:', rendered)
        self.assertNotIn('kind: DeviceClass', rendered)


if __name__ == '__main__':
    unittest.main()
