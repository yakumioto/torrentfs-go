"""Guard the pipeline shape and the image-publishing contract.

Two things are load-bearing here and both are easy to undo by accident:

* only a release tag may publish an image, so a pull request or a push to main
  can never overwrite a published tag;
* the pull request gate stays small, because every extra job pays the checkout,
  toolchain, and frontend build again.

One more thing is load-bearing, in a way that is invisible in a normal pull
request: the four gate jobs are required status checks. A check only reports on
a commit when its workflow runs, so the path filter that used to skip a
documentation-only change has moved from the workflow trigger into a job
condition. Restoring `paths-ignore` would leave documentation pull requests
pending forever.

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
        gates = {name: job for name, job in jobs.items() if name != "changes"}
        self.assertLessEqual(
            len(gates),
            4,
            "the gate is four jobs at most: every job repeats checkout, toolchains and the frontend build",
        )


class RequiredCheckTest(unittest.TestCase):
    """The four gate names are configured as required checks on `main`."""

    def setUp(self):
        self.workflow = load("ci.yml")
        self.jobs = self.workflow["jobs"]
        self.gates = {name: job for name, job in self.jobs.items() if name != "changes"}

    def test_ci_runs_on_every_pull_request(self):
        triggers_here = triggers(self.workflow)
        for event in ("push", "pull_request"):
            self.assertIn(event, triggers_here)
            self.assertNotIn(
                "paths-ignore",
                triggers_here[event],
                "a filtered-out workflow produces no check run, and a required check that never runs stays pending",
            )
            self.assertNotIn(
                "paths",
                triggers_here[event],
                "a filtered-out workflow produces no check run, and a required check that never runs stays pending",
            )

    def test_a_documentation_only_change_skips_the_gates_by_condition(self):
        changes = self.jobs["changes"]
        self.assertIn("code", changes["outputs"], "the detector must export its verdict")
        for name, job in self.gates.items():
            self.assertEqual(
                job.get("needs"),
                "changes",
                f"{name} must depend on the detector so its condition can read the verdict",
            )
            self.assertIn(
                "needs.changes.outputs.code",
                job.get("if", ""),
                f"{name} must skip itself when the change is documentation only",
            )
            self.assertIn(
                "!cancelled()",
                job.get("if", ""),
                f"{name} must still run when the detector itself fails, not silently report success",
            )

    def test_the_gates_report_their_own_names(self):
        self.assertEqual(
            {
                "build, vet, lint, generated files",
                "unit and race tests",
                "real FUSE mount tests (required)",
                "container smoke tests",
            },
            {job["name"] for job in self.gates.values()},
            "these four names are the required checks on main; renaming one silently unblocks merges",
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
