// A small syntax highlighter for the files of a job bundle (#367). It never changes the text: it splits each line into tokens
// that the page renders as text nodes, coloured by kind. Direction controls are tokens of their own, split out by the file viewer's
// viewLines so the approval page marks them exactly as the Files viewer does. There is no dependency and no HTML: what is
// highlighted is data.
import { viewLines } from "./files";

export type TokenKind = "" | "kw" | "str" | "com" | "num" | "key" | "var" | "fn";
export type Token =
  | { text: string; kind: TokenKind }
  | { text: string; kind: "bidi"; bidi: string };

const keywords: Record<string, Set<string>> = {
  shell: new Set("if then else elif fi for in do done case esac function export local readonly return exit while until select time set unset shift source eval exec trap read python3 python sh bash".split(" ")),
  python: new Set("False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield".split(" ")),
  go: new Set("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false".split(" ")),
  js: new Set("async await break case catch class const continue debugger default delete do else export extends finally for function if import in instanceof let new return super switch this throw try typeof var void while with yield true false null undefined interface type enum implements private public protected readonly declare".split(" ")),
  yaml: new Set("true false null yes no on off".split(" ")),
  json: new Set("true false null".split(" ")),
};

/** The language of a bundle file, from its extension or its shebang. */
export function languageOf(path: string, text = ""): "shell" | "python" | "go" | "js" | "yaml" | "json" | "text" {
  const name = path.toLowerCase();
  const ext = name.includes(".") ? name.slice(name.lastIndexOf(".") + 1) : "";
  const first = text.split("\n", 1)[0] ?? "";
  if (first.startsWith("#!")) {
    if (/\b(python|python3)\b/.test(first)) return "python";
    if (/\b(ba|z|da|k)?sh\b/.test(first)) return "shell";
  }
  switch (ext) {
    case "sh": case "bash": case "zsh": case "ksh":
      return "shell";
    case "py":
      return "python";
    case "go":
      return "go";
    case "js": case "jsx": case "ts": case "tsx": case "mjs": case "cjs": case "svelte": case "vue":
      return "js";
    case "yml": case "yaml":
      return "yaml";
    case "json":
      return "json";
    default:
      return "text";
  }
}

const identStart = /[A-Za-z_]/;
const ident = /[A-Za-z0-9_]/;
const digit = /[0-9]/;

/** Tokenize text into lines of tokens. Concatenating a line's token texts gives the line back exactly. */
export function highlight(text: string, language: string): Token[][] {
  const lines = text.split("\n");
  const out: Token[][] = [];
  let blockComment = false;
  const lineComment = language === "shell" || language === "python" || language === "yaml" ? "#" : language === "go" || language === "js" ? "//" : "";
  const keywordsFor = keywords[language] ?? new Set<string>();
  const quoteTokens = new Set(["'", '"']);
  for (const line of lines) {
    const tokens: Token[] = [];
    let i = 0;
    const push = (end: number, kind: TokenKind) => {
      if (end > i) tokens.push({ text: line.slice(i, end), kind });
      i = end;
    };
    while (i < line.length) {
      if (blockComment) {
        const end = line.indexOf("*/", i);
        if (end < 0) {
          push(line.length, "com");
          break;
        }
        push(end + 2, "com");
        blockComment = false;
        continue;
      }
      const ch = line[i]!;
      if (ch === " " || ch === "\t" || ch === "\r") {
        let j = i + 1;
        while (j < line.length && (line[j] === " " || line[j] === "\t" || line[j] === "\r")) j++;
        push(j, "");
        continue;
      }
      if ((language === "go" || language === "js") && ch === "/" && line[i + 1] === "*") {
        const end = line.indexOf("*/", i + 2);
        if (end < 0) {
          push(line.length, "com");
          blockComment = true;
          break;
        }
        push(end + 2, "com");
        continue;
      }
      if (lineComment && line.startsWith(lineComment, i)) {
        if (language === "yaml" && i > 0 && !/\s/.test(line[i - 1] ?? "")) {
          // a # inside a word is part of it
        } else {
          push(line.length, "com");
          break;
        }
      }
      if (quoteTokens.has(ch) || (ch === "`" && language === "js")) {
        const quote = ch;
        let j = i + 1;
        let closed = false;
        while (j < line.length) {
          if (line[j] === "\\") {
            j += 2;
            continue;
          }
          if (line[j] === quote) {
            j++;
            closed = true;
            break;
          }
          j++;
        }
        const isKey = language === "json" && /^\s*:/.test(line.slice(j));
        push(Math.min(j, line.length), isKey ? "key" : "str");
        if (!closed) break;
        continue;
      }
      if (ch === "$" && language === "shell") {
        let j = i + 1;
        if (line[j] === "{") {
          const end = line.indexOf("}", j + 1);
          j = end < 0 ? line.length : end + 1;
        } else {
          while (j < line.length && /[A-Za-z0-9_@*#?$!-]/.test(line[j]!)) j++;
          if (j === i + 1) j = i + 1;
        }
        push(j, j > i + 1 ? "var" : "");
        continue;
      }
      if (digit.test(ch) || (ch === "-" && digit.test(line[i + 1] ?? "") && (i === 0 || !ident.test(line[i - 1] ?? "")))) {
        let j = i + 1;
        while (j < line.length && /[0-9a-fA-FxX._]/.test(line[j]!)) j++;
        push(j, "num");
        continue;
      }
      if (identStart.test(ch)) {
        let j = i + 1;
        while (j < line.length && (ident.test(line[j]!) || (language === "shell" && line[j] === "-"))) j++;
        const word = line.slice(i, j);
        let kind: TokenKind = keywordsFor.has(word) ? "kw" : "";
        if (kind === "" && (language === "yaml" || language === "json")) {
          let k = j;
          while (k < line.length && (line[k] === " " || line[k] === "\t")) k++;
          if (line[k] === ":") kind = "key";
        }
        if (kind === "" && language === "python" && line[j] === "(") kind = "fn";
        if (kind === "" && (language === "go" || language === "js") && line[j] === "(") kind = "fn";
        push(j, kind);
        continue;
      }
      push(i + 1, "");
    }
    if (tokens.length === 0) tokens.push({ text: "", kind: "" });
    out.push(tokens);
  }
  return out.map((line) => splitBidi(line));
}

/** Splits direction controls out of a line's tokens, using viewLines' rules, so they render as marks wherever they stand. */
function splitBidi(line: Token[]): Token[] {
  const out: Token[] = [];
  for (const token of line) {
    if (token.kind === "bidi" || token.text === "") {
      out.push(token);
      continue;
    }
    for (const row of viewLines(token.text)) {
      for (const piece of row) {
        if ("bidi" in piece) {
          const raw = String.fromCodePoint(parseInt(piece.bidi.slice(2), 16));
          out.push({ text: raw, kind: "bidi", bidi: piece.bidi });
        } else {
          out.push({ text: piece.text, kind: token.kind });
        }
      }
    }
  }
  return out.length > 0 ? out : [{ text: "", kind: "" }];
}
