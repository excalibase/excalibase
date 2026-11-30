import importlib.util
import pathlib
import unittest

spec = importlib.util.spec_from_file_location("pinned_images", pathlib.Path(__file__).with_name("pinned-images.py"))
pinned = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pinned)

DIGEST = "@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"

REFUSED = {
    "plain": "    image: alpine:3.20",
    "qualified": "    image: docker.io/library/alpine:3.20",
    "double quoted": '    image: "alpine:3.20"',
    "single quoted": "    image: 'nats:2.10'",
    "two spaces": "    image:  alpine:3.20",
    "list item": "      - image: alpine:3.20",
    "default names an unpinned image": "    image: ${EDGE_IMAGE:-caddy:2.11}",
    "quoted inside a default": '    image: ${EDGE_IMAGE:-"alpine:3.20"}',
    "bare variable": "    image: ${EDGE_IMAGE}",
    "empty default of an image key": "    image: ${EDGE_IMAGE:-}",
    "env value": "      POSTGRES_IMAGE: postgres:17-alpine",
    "env value in a default": "      TOOLS_IMAGE: ${TOOLS_IMAGE:-alpine:3.20}",
    "shell assignment": "POSTGRES_IMAGE=postgres:17-alpine",
    "an anchor": "x-edge-image: &edge caddy:2.11",
    "a list in a value": "      PROXY_IMAGES: nats:2.10@" + DIGEST[1:] + ",alpine:3.20",
    "an unpinned image first in a list": "      PROXY_IMAGES: alpine:3.20,nats:2.10@" + DIGEST[1:],
    "digest cut short": "    image: alpine@sha256:d9e8",
    "digest-less tag after a comment mark": "    image: docker.io/library/alpine:3.20#x",
    "comment holds the digest": "    image: alpine:3.20 # " + DIGEST,
    "unknown registry": "    image: registry.example.com/foo/bar:1",
    "local registry": "    image: localhost:5000/foo/bar:1",
    "platform image on latest": "    image: docker.io/excalibase/provisioning:latest",
    "platform image with no tag": "    image: excalibase/studio",
    "platform image on a fixed tag": "    image: docker.io/excalibase/studio:1.8.0",
    "flow mapping": "  edge: {image: alpine:3.20}",
    "flow mapping, later key": '  edge: {name: x, image: "alpine:3.20", restart: no}',
    "flow mapping with a default": "  edge: {image: ${EDGE:-alpine:3.20}}",
    "block scalar": "    image: >-\n      alpine:3.20",
    "nested defaults": "    image: ${A:-${B:-alpine:3.20}}",
    "assigning default": "    image: ${EDGE_IMAGE:=alpine:3.20}",
    "platform image, release tag without a default": "    image: docker.io/excalibase/provisioning:${TAG}",
    "platform image, something after the tag": "    image: docker.io/excalibase/provisioning:${TAG:-1.8.0}@x",
    "a name that only begins like a platform image": "    image: excalibase/provisioningx:1",
    "upper case registry": "    image: Docker.io/library/alpine:3.20",
    "docker container run": "docker container run --rm alpine:3.20 true",
    "docker image pull": "docker image pull alpine:3.20",
    "docker with a global flag": "docker --context x run alpine:3.20",
    "docker with a global flag and an equals": "docker --host=unix:///s run alpine:3.20",
    "sudo docker": "sudo docker run alpine:3.20",
    "nerdctl": "nerdctl run alpine:3.20",
    "run with equals flags": "podman run --name=x --network host alpine:3.20",
    "run with an entrypoint": "docker run --entrypoint sh alpine:3.20",
    "run with env-file and -it": "docker run -it --env-file f alpine:3.20",
    "run with platform": "docker run --platform linux/amd64 alpine:3.20",
    "run with a glued -e": "docker run -eX=1 alpine:3.20",
    "pull all tags": "docker pull -a alpine",
    "run from a variable": 'img=alpine:3.20\ndocker run "$img"',
    "docker run": "docker run --rm alpine:3.20 true",
    "docker run, no tag": "$podman_api run -d alpine sleep 1",
    "docker run, flags with values": 'docker run --rm --name probe --network net -e A=1 -v /a:/b alpine:3.20 true',
    "docker run, quoted": 'docker run --rm "ghcr.io/foo/bar:1"',
    "docker run, unknown registry": "docker run --rm registry.example.com/foo/bar:1",
    "docker run, local registry": "docker run --rm localhost:5000/foo/bar:1",
    "docker pull": "podman pull docker.io/library/alpine:3.20",
    "docker create": "$DOCKER create alpine:3.20",
    "continued line": "docker run -d --name x \\\n  --health-cmd true \\\n  alpine:3.20 sleep 1",
    "a registry reference in a command": "  curl docker.io/library/alpine:3.20",
}

ACCEPTED = {
    "pinned": "    image: docker.io/library/alpine:3.20" + DIGEST,
    "pinned, quoted": '    image: "alpine:3.20' + DIGEST + '"',
    "pinned with a comment": "    image: alpine:3.20" + DIGEST + " # the probe",
    "default pinned": "    image: ${EDGE_IMAGE:-caddy:2.11" + DIGEST + "}",
    "platform image on the release tag": "    image: docker.io/excalibase/provisioning:${TAG:-1.8.0}",
    "platform image in a default": "      EGRESS_IMAGE: ${EGRESS_IMAGE:-docker.io/excalibase/provisioning:${TAG:-1.8.0}}",
    "optional image, empty default": "      APP_EGRESS_LIMITER_IMAGE: ${APP_EGRESS_LIMITER_IMAGE:-}",
    "optional pinned image": "      PROXY_IMAGES: ${ON:+excalibase/gateway:0.1@" + DIGEST[1:] + "}",
    "flow mapping, pinned": "  edge: {image: alpine:3.20" + DIGEST + "}",
    "flow mapping, optional image": "      X: ${APP_EGRESS_LIMITER_IMAGE:-}",
    "docker with a global flag, pinned": "docker --context x run alpine:3.20" + DIGEST,
    "docker container run, pinned": "docker container run --rm alpine:3.20" + DIGEST,
    "block scalar, pinned": "    image: >-\n      alpine:3.20" + DIGEST,
    "an alias": "      PROXY_CDC_IMAGES: *watcher_image",
    "docker run, pinned": "docker run --rm alpine:3.20" + DIGEST + " true",
    "a comment": "# image: alpine:3.20",
    "something that is not an image key": "    imagePullPolicy: Always",
    "not an engine command": "echo run alpine",
}


class PinnedImages(unittest.TestCase):
    def test_refused(self):
        for name, text in REFUSED.items():
            with self.subTest(name):
                self.assertTrue(pinned.check_text(text), f"accepted: {text!r}")

    def test_accepted(self):
        for name, text in ACCEPTED.items():
            with self.subTest(name):
                self.assertEqual(pinned.check_text(text), [], f"refused: {text!r}")

    def test_the_install_files_are_all_scanned(self):
        root = pathlib.Path(__file__).resolve().parent.parent
        names = {p.name for p in pinned.install_files(root)}
        for expected in ("compose.yaml", "init.sh", "bootstrap.sh", "preflight.sh", "host-firewall.sh", "objectstore-setup.sh", "loki.yaml", "loki-s3.yaml"):
            self.assertIn(expected, names)
        self.assertNotIn("single-host.sh", names)
        self.assertNotIn("boot-smoke.sh", names)

    def test_the_install_is_pinned(self):
        root = pathlib.Path(__file__).resolve().parent.parent
        problems = [(p.name, n, r) for p in pinned.install_files(root) for n, r in pinned.check_text(p.read_text(encoding="utf-8"))]
        self.assertEqual(problems, [])


if __name__ == "__main__":
    unittest.main()
