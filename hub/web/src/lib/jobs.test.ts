import { describe, expect, it } from "vitest";
import { DEFAULT_JOB_PIDS, imageRef, jobResourcesText, jobStateKind, jobStateLabel, mainFileOf } from "./jobs";

describe("jobs", () => {
  it("shows an image as its repository at the resolved digest", () => {
    expect(imageRef({ image: "docker.io/library/alpine:3", digest: "sha256:abc" })).toBe("docker.io/library/alpine@sha256:abc");
    expect(imageRef({ image: "registry.example:5000/team/app:1", digest: "sha256:abc" })).toBe("registry.example:5000/team/app@sha256:abc");
    expect(imageRef({ image: "alpine", digest: "sha256:abc", imageDigest: "alpine@sha256:abc" })).toBe("alpine@sha256:abc");
    expect(imageRef({ image: "alpine:3", reference: "docker.io/library/alpine@sha256:def" })).toBe("docker.io/library/alpine@sha256:def");
  });

  it("names states and how each is shown", () => {
    expect(jobStateKind("pending")).toBe("waiting");
    expect(jobStateKind("running")).toBe("running");
    expect(jobStateKind("denied")).toBe("error");
    expect(jobStateLabel("pending")).toBe("waiting for approval");
    expect(jobStateLabel("killed")).toBe("killed");
  });

  it("finds the main file in a command", () => {
    expect(mainFileOf(["./deploy.sh", "--now"])).toBe("deploy.sh");
    expect(mainFileOf(["scripts/run.py"])).toBe("scripts/run.py");
    expect(mainFileOf([])).toBe("");
  });

  it("says a job's effective resource limits, including the default pids when the template sets none", () => {
    expect(DEFAULT_JOB_PIDS).toBe(4096);
    expect(jobResourcesText({ cpus: 1.5, memory: "512m", pids: 64 })).toBe("1.5 CPUs · memory 512m · pids 64");
    expect(jobResourcesText({ cpus: 1 })).toBe("1 CPU · pids 4096");
    expect(jobResourcesText({ memory: "4g" })).toBe("memory 4g · pids 4096");
    expect(jobResourcesText({ pids: 64 })).toBe("pids 64");
    expect(jobResourcesText({})).toBe("pids 4096");
    expect(jobResourcesText(undefined)).toBe("pids 4096");
  });
});
