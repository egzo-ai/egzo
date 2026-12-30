// The first-project page's choices, and the two files they make: egzo.yaml and a .env stub. It gets a first agent running; everything
// else is in the docs. The keys are filled in on the person's machine: none is typed in the hub.

/** The provider types offered: their label, and the variable their key goes in. */
const types = {
  anthropic: ["Anthropic", "ANTHROPIC_API_KEY"],
  openai: ["OpenAI", "OPENAI_API_KEY"],
  "opencode-go": ["OpenCode Go (subscription)", "OPENCODE_API_KEY"],
  opencode: ["OpenCode (pay as you go)", "OPENCODE_API_KEY"],
  openrouter: ["OpenRouter", "OPENROUTER_API_KEY"],
  google: ["Google Gemini", "GEMINI_API_KEY"],
  xai: ["xAI", "XAI_API_KEY"],
  groq: ["Groq", "GROQ_API_KEY"],
  mistral: ["Mistral", "MISTRAL_API_KEY"],
  deepseek: ["DeepSeek", "DEEPSEEK_API_KEY"],
  cerebras: ["Cerebras", "CEREBRAS_API_KEY"],
  togetherai: ["Together AI", "TOGETHER_API_KEY"],
  moonshotai: ["Moonshot AI", "MOONSHOT_API_KEY"],
  "fireworks-ai": ["Fireworks AI", "FIREWORKS_API_KEY"],
  "zai-coding-plan": ["Z.AI Coding Plan (subscription)", "ZAI_API_KEY"],
  zai: ["Z.AI (pay as you go)", "ZAI_API_KEY"],
} as const;

export type ProviderType = keyof typeof types;
/** "free" is OpenCode's free models, which need no account: the file then has no provider. */
export type ProviderChoice = ProviderType | "free";
export type HarnessName = "opencode" | "claude-code" | "codex" | "pi";
export type Auth = "oauth" | "setup-token" | "key";

const named = Object.keys(types) as ProviderType[];

/** Each harness: its label, the name of its template, and the providers it takes, the default first. */
export const harnesses: Record<HarnessName, { label: string; agent: string; providers: ProviderChoice[] }> = {
  opencode: { label: "OpenCode", agent: "opencode", providers: ["free", ...named] },
  "claude-code": { label: "Claude Code", agent: "claude", providers: ["anthropic", "opencode-go", "opencode"] },
  codex: { label: "Codex", agent: "codex", providers: ["openai", "opencode-go", "opencode"] },
  pi: { label: "pi", agent: "pi", providers: ["opencode-go", ...named.filter((t) => t !== "opencode-go" && t !== "zai")] },
};
export const harnessNames = Object.keys(harnesses) as HarnessName[];

export const authLabel: Record<Auth, string> = { oauth: "Subscription, sign in", "setup-token": "Subscription, setup token", key: "API key" };
export const providerLabel = (p: ProviderChoice): string => (p === "free" ? "Free models (no account)" : types[p][0]);

/** The ways to authenticate with a provider in a harness, the default first. */
export function authsOf(harness: HarnessName, provider: ProviderChoice): Auth[] {
  if (provider === "free") return [];
  if (harness === "claude-code" && provider === "anthropic") return ["oauth", "setup-token", "key"];
  if (harness === "codex" && provider === "openai") return ["oauth", "key"];
  return ["key"];
}

/** The model of a provider that has no default of its own, or "". */
export const defaultModel = (p: ProviderChoice): string => (p === "opencode-go" || p === "opencode" ? "glm-5.4" : "");

export interface FirstProject {
  harness: HarnessName;
  provider: ProviderChoice;
  auth: Auth | "";
  model: string;
  name: string;
  /** The git repository the agent works in, or "": an empty folder. */
  repo: string;
  /** Whether the repository needs a GitHub token. */
  token: boolean;
}

export const validName = (name: string): boolean => /^[a-z0-9][a-z0-9_-]{0,62}$/.test(name);
export const validRepo = (repo: string): boolean => repo === "" || /^https:\/\/[^\s/@]+\/\S+$/.test(repo);

/** The project's secret key: 32 random bytes, made in the browser. */
export const newSecretKey = (): string => [...crypto.getRandomValues(new Uint8Array(32))].map((b) => b.toString(16).padStart(2, "0")).join("");

const scalar = (v: string) => (/^[A-Za-z][A-Za-z0-9._/-]*$/.test(v) && !/^(true|false|yes|no|on|off|null|y|n)$/i.test(v) ? v : JSON.stringify(v));

/** egzo.yaml. */
export function projectFile(f: FirstProject, hub: string): string {
  const out = [`name: ${scalar(f.name)}`, `hub: ${hub}`, "secret_key: env/EGZO_PROJECT_SECRET_KEY", ""];
  if (f.provider !== "free") {
    const credential = f.auth === "oauth" ? "{ method: oauth }" : f.auth === "setup-token" ? "{ method: setup-token, secret: env/CLAUDE_TOKEN }" : `env/${types[f.provider][1]}`;
    out.push("providers:", `  ${f.provider}: { type: ${f.provider}, credential: ${credential} }`, "");
  }
  out.push("egress:", "  default:", '    allow: ["*"]          # full internet access');
  if (f.repo && f.token) out.push("    services:", "      github: env/GITHUB_TOKEN");
  out.push("", "workspaces:");
  if (f.repo) out.push("  repo:", `    git: { url: ${JSON.stringify(f.repo)} }`);
  else out.push("  files: {}");
  out.push("", "agents:", `  ${harnesses[f.harness].agent}:`, `    harness: ${f.harness}`);
  if (f.provider !== "free") out.push(`    provider: ${f.provider}`);
  const model = f.provider === "free" ? "" : f.model || defaultModel(f.provider);
  if (model) out.push(`    model: ${scalar(model)}`);
  out.push(`    workspaces: [${f.repo ? "repo" : "files"}]`);
  return out.join("\n") + "\n";
}

/** The .env stub: the secret key filled in, and an empty line for each secret the person has to add. */
export function envFile(f: FirstProject, secretKey: string): string {
  const out = ["# made in your browser, not sent to the hub", `EGZO_PROJECT_SECRET_KEY=${secretKey}`];
  if (f.auth === "setup-token") out.push("", "# from: claude setup-token", "CLAUDE_TOKEN=");
  if (f.auth === "key" && f.provider !== "free") out.push("", `# ${types[f.provider][0].replace(/ \(.*/, "")} API key`, `${types[f.provider][1]}=`);
  if (f.repo && f.token) out.push("", "# GitHub token", "GITHUB_TOKEN=");
  return out.join("\n") + "\n";
}

/** A shell command that writes a file. */
export const writeCommand = (file: string, text: string): string => `cat > ${file} <<'EOF'\n${text}EOF\n`;

/** How many values of a .env stub are still to fill in. */
export const blanks = (env: string): number => (env.match(/^[A-Z_]+=$/gm) ?? []).length;

export interface Piece {
  text: string;
  kind: "" | "comment" | "blank";
}
/** A file in pieces to show: its comments, and the values to fill in. */
export function pieces(text: string): Piece[] {
  const out: Piece[] = [];
  for (const line of text.trimEnd().split("\n")) {
    const comment = line.search(/(^|\s)#/);
    if (comment >= 0) out.push({ text: line.slice(0, comment), kind: "" }, { text: line.slice(comment), kind: "comment" });
    else out.push({ text: line, kind: "" });
    if (/^[A-Z_]+=$/.test(line)) out.push({ text: "fill in", kind: "blank" });
    out.push({ text: "\n", kind: "" });
  }
  out.pop();
  return out.filter((p) => p.text);
}
