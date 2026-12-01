// Features of the link's protocol (docs/reference/hub-link.md, "Features"): what needs one the hub and the project's link do not both have
// is disabled, with the reason, rather than left to fail.
import type { FeatureOff } from "./types";

export interface HasFeatures {
  features?: string[] | null;
  featuresOff?: FeatureOff[];
}

/** A feature by its name, whatever its version: messages_v2 is a version of messages. */
const sameFeature = (name: string, feature: string) => name === feature || name.startsWith(feature + "_v");

/** Why a feature is off for a project, or "" when some version of it is in use, or when the hub cannot tell (the project is offline). */
export function featureOff(p: HasFeatures | null | undefined, feature: string): string {
  if (!p?.features || p.features.some((f) => sameFeature(f, feature))) return "";
  const off = p.featuresOff?.find((f) => sameFeature(f.feature, feature));
  const reason = off?.reason ?? `the hub and the project's link do not both have ${feature}`;
  return reason.charAt(0).toUpperCase() + reason.slice(1) + ".";
}
