"""Guard the pipeline shape and the image-publishing contract.

Two things are load-bearing here and both are easy to undo by accident:

* only a release tag may publish an image, so a pull request or a push to main
  can never overwrite a published tag;
* the pull request gate stays small, because every extra job pays the checkout,
  toolchain, and frontend build again.

The checks read the workflow files as text, so they need no network and no
container runtime.
"""

from pathlib import Path
import unittest

import yaml


ROOT = Path(__file__).resolve().parents[2]
WORKFLOWS = ROOT / ".github" / "workflows"


def load(name):
    return yaml.safe_load((WORKFLOWS / name).read_text(encoding="utf-8"))


def triggers(workflow):
    # YAML 1.1 turns the `on` key into the boolean True.
    return workflow.get("on") or workflow.get(True) or {}


def image_builds(workflow):
    return [
        step
        for job in workflow["jobs"].values()
        for step in job.get("steps", [])
        if step.get("uses", "").startswith("docker/build-push-action@")
    ]


def as_set(value):
    return {item.strip() for item in value.splitlines() if item.strip()}


class PipelineShapeTest(unittest.TestCase):
    def test_only_the_release_workflow_publishes_images(self):
        publishers = {
            path.name: len(
                [step for step in image_builds(load(path.name)) if step["with"].get("push") is True]
            )
            for path in sorted(WORKFLOWS.glob("*.yml"))
            if any(step["with"].get("push") is True for step in image_builds(load(path.name)))
        }
        self.assertEqual(
            publishers,
            {"release.yml": 1},
            "exactly one workflow may push an image, and it must be the tag-triggered release",
        )

    def test_no_workflow_runs_on_a_schedule(self):
        for path in sorted(WORKFLOWS.glob("*.yml")):
            self.assertNotIn(
                "schedule",
                triggers(load(path.name)),
                f"{path.name} must not publish or test on a timer; a release tag is the trigger",
            )

    def test_the_pull_request_gate_stays_small(self):
        jobs = load("ci.yml")["jobs"]
        self.assertLessEqual(
            len(jobs),
            4,
            "the gate is four jobs at most: every job repeats checkout, toolchains and the frontend build",
        )


class ReleasePublishTest(unittest.TestCase):
    def setUp(self):
        self.workflow = load("release.yml")
        publishing = [
            step for step in image_builds(self.workflow) if step["with"].get("push") is True
        ]
        self.assertEqual(len(publishing), 1, "publish both architectures in a single build")
        self.publish = publishing[0]
        self.version = "${{ steps.metadata.outputs.version }}"

    def test_publishes_exactly_the_version_tag_for_both_architectures(self):
        self.assertEqual(
            as_set(self.publish["with"]["tags"]),
            {f"${{{{ env.IMAGE_REPOSITORY }}}}:{self.version}"},
            "publish the version tag only: no latest and no rolling tag",
        )
        self.assertEqual(
            {platform.strip() for platform in self.publish["with"]["platforms"].split(",")},
            {"linux/amd64", "linux/arm64"},
        )

    def test_every_image_build_injects_the_version(self):
        builds = image_builds(self.workflow)
        self.assertTrue(builds, "the release workflow must build images")
        for step in builds:
            self.assertEqual(
                step["with"].get("build-args", "").strip(),
                f"VERSION={self.version}",
                "every build must bake the version into the binary so --version matches the tag",
            )

    def test_validation_builds_are_loaded_and_not_pushed(self):
        validation = [step for step in image_builds(self.workflow) if step is not self.publish]
        self.assertEqual(len(validation), 2, "one single-architecture build per platform")
        for step in validation:
            self.assertIs(step["with"].get("load"), True)
            self.assertNotIn("push", step["with"], "validation builds must stay local")

    def test_only_a_semver_tag_triggers_the_release(self):
        self.assertEqual(set(triggers(self.workflow)), {"push"}, "a release runs on tags only")
        self.assertEqual(triggers(self.workflow)["push"]["tags"], ["v*.*.*"])


if __name__ == "__main__":
    unittest.main()
