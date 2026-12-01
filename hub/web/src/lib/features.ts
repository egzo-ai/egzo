// Features of the link's protocol (docs/reference/hub-link.md, "Features"): what needs one the hub and the project's link do not both have
// is disabled, with the reason, rather than left to fail.
import type { FeatureOff } from "./types";

export interface HasFeatures {
  features?: string[] | null;
  featuresOff?: FeatureOff[];
}

/** Why a feature is off for a project, or "" when it is in use, or when the hub cannot tell (the project is offline). */
export function featureOff(p: HasFeatures | null | undefined, feature: string): string {
  if (!p?.features || p.features.includes(feature)) return "";
  const off = p.featuresOff?.find((f) => f.feature === feature);
  const reason = off?.reason ?? `the hub and the project's link do not both have ${feature}`;
  return reason.charAt(0).toUpperCase() + reason.slice(1) + ".";
}
