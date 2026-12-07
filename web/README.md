# web

The kaddie-ui single-page application (React 18, Vite, TypeScript, react-router-dom),
embedded in the kaddie-ui binary.

- `npm run dev` serves it with the API proxied to a local kaddie-ui on :8443.
- `make web` builds it and copies `web/dist` into `cmd/kaddie-ui/dist` (this overwrites
  the committed placeholder `index.html`; `make web-clean` restores it).
- `make test-spa` runs lint, typecheck, vitest, build and the CSP check.
- ESLint rule `kaddie/no-unsafe-render` (`web/eslint-rules/`) bans `dangerouslySetInnerHTML`,
  JSX `<a>` and react-router `Link`/`NavLink` outside `src/components/ObjectRef/` and
  `src/components/AppLink/`.
- `scripts/check-csp.mjs` fails the build when `dist/` could not run under the CSP.
