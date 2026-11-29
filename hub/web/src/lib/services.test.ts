import { describe, expect, it } from "vitest";
import { credentialOf, stateDot, statePill } from "./services";
import type { CredentialService } from "./types";

const service = (fields: Partial<CredentialService>): CredentialService => ({
  name: "s", hosts: [], paths: [], kind: "none", profiles: [], templates: [], state: "none", text: "", ...fields,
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

  it("names the credential and never more", () => {
    expect(credentialOf(service({ kind: "header", secret: "main/github/token", header: "Authorization" }))).toBe("vault secret main/github/token in the Authorization header");
    expect(credentialOf(service({ kind: "placeholder", secret: "env/PW", placeholder: "PW" }))).toBe("vault secret env/PW for the placeholder PW");
    expect(credentialOf(service({ kind: "oauth" }))).toBe("OAuth sign-in");
  });
});
