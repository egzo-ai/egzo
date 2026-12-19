import { describe, expect, it } from "vitest";
import { secretRef, stateDot, stateNote, statePill } from "./services";
import type { CredentialService } from "./types";

const service = (fields: Partial<CredentialService>): CredentialService => ({
  name: "s", hosts: [], paths: [], kind: "none", profiles: [], templates: [], state: "none", ...fields,
});

describe("services", () => {
  it("colours a rejection and an ended sign-in red, a missing sign-in amber, a working credential green", () => {
    expect(stateDot("rejected")).toBe("error");
    expect(stateDot("ended")).toBe("error");
    expect(stateDot("signed-out")).toBe("warn");
    expect(stateDot("ok")).toBe("running");
    expect(stateDot("live")).toBe("running");
    expect(stateDot("unused")).toBe("stopped");
    expect(statePill("rejected")).toEqual(["error", "rejected recently"]);
  });

  it("splits a secret's reference into its vault and its name", () => {
    expect(secretRef("main/github/token")).toEqual({ vault: "main", name: "github/token" });
    expect(secretRef("token")).toEqual({ vault: "", name: "token" });
  });

  it("says under a state only what the pill and the columns do not", () => {
    expect(stateNote(service({ state: "rejected", use: { rejectedStatus: 401 } }))).toBe("answered 401");
    expect(stateNote(service({ state: "ended", signIn: { state: "ended", ended: "the provider refused the refresh" } }))).toBe("the provider refused the refresh");
    expect(stateNote(service({ state: "signed-out" }))).toBe("new agents will ask to sign in");
    expect(stateNote(service({ state: "unknown" }), "the proxy is not running")).toBe("the proxy is not running");
    expect(stateNote(service({ state: "unused" }))).toBe("");
    expect(stateNote(service({ state: "live" }))).toBe("");
  });
});
