export default `Merging into \`main\` starts verification. Mainworks deploys verified commits directly from main without a release branch. After a healthy self-deploy, the coordinator pushes a \`vYYYY.M.D-<sha12>\` tag. Both the coordinator and deployment records must identify the official repository. Either record can still use its original name after the rename.

The tag starts the Publish workflow on GitHub Actions. It pushes both GHCR images (\`mainworks\`, \`mainworks-trial\`) with \`GITHUB_TOKEN\`, then publishes \`@cryptob1/mainworks\` with npm OIDC provenance. Publishing runs apart from merge and deploy, and the host holds no publish token. Check the workflow result and \`mainworks lead status\` for npm's latest version.

One-time owner setup:

1. From your npm login, publish a \`@cryptob1/mainworks\` placeholder \`0.0.0\` with \`npm publish --access public\`.
2. In npm package settings, add a **Trusted Publisher**: GitHub Actions, **cryptob1/mainworks**, workflow **publish.yml**.
3. In each GHCR package (**mainworks**, **mainworks-trial**), grant **cryptob1/mainworks** Actions write access.`;
