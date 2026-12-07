declare const process: { env: Record<string, string | undefined> };
declare module 'node:fs' {
  export function writeFileSync(path: string, data: string): void;
  export function existsSync(path: string): boolean;
}
declare module 'node:path' {
  export function join(...parts: string[]): string;
}
