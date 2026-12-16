# Foundry's Helm chart

Helix Foundry on Kubernetes, in one of two modes:

| `mode`  | Who it's for                                | Sign-in                                                               | MySQL          | Objects                  | Reached at                                         |
| ------- | ------------------------------------------- | --------------------------------------------------------------------- | -------------- | ------------------------ | -------------------------------------------------- |
| `local` | One owner, as `local/compose.yaml` runs it  | None: the site token is the owner                                     | In the cluster | SeaweedFS in the cluster | A port-forward to `http://localhost:3000`          |
| `team`  | A company's install in its own cloud (BYOC) | The company's identity provider (OIDC); owner, admin and member roles | RDS            | AWS S3                   | Its own domain, through a Ryvn Route or an Ingress |

Both run the same `foundry` image (API and workers in one process) with the
ontology agent beside it in one pod, and a single-node HelixDB. Team mode
runs the team build of the site (`ghcr.io/helixdb/foundry-site-team`) and
talks to nothing of Helix's: no telemetry, no Slack relay.

Published to `oci://ghcr.io/helixdb/charts/foundry` by
`.github/workflows/chart.yml`. Companies' installs are made through Ryvn from
the private `HelixDB/helix-foundry-customer-installs` repository, whose
blueprint sets the team values below from its Terraform's outputs.

## Values

| Value                                                                                             | Default                                                    | Meaning                                                                                                                                                                                                                                                                                                                                                                                 |
| ------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `mode`                                                                                            | `local`                                                    | `local` or `team`.                                                                                                                                                                                                                                                                                                                                                                      |
| `images.*`                                                                                        | One release's, by tag and digest                           | `foundry`, `site` (local), `siteTeam` (team), `ontologyAgent`, `helix`; `storage`, `mysql` (local only); `kubectl` (the secrets Job). `foundry` and `ontologyAgent` must be the same contract version.                                                                                                                                                                                  |
| `site.origin`                                                                                     | `http://localhost:3000`                                    | Where browsers reach the site. Local: loopback only. Team: the install's `https://` origin.                                                                                                                                                                                                                                                                                             |
| `site.ssoLabel`                                                                                   | `""`                                                       | Team: the sign-in button's text (`Sign in with SSO` when empty).                                                                                                                                                                                                                                                                                                                        |
| `route.enabled`, `route.exposure`, `route.domains`                                                | off, `public`, `[]`                                        | A Ryvn Route to the site (Ryvn-provisioned clusters). Domains default to `site.origin`'s host. Ryvn issues the certificates; a custom domain needs the two DNS records Ryvn shows.                                                                                                                                                                                                      |
| `ingress.enabled`, `className`, `clusterIssuer`, `host`, `tlsSecretName`, `annotations`           | off, `external-nginx`, `external-issuer`, `""`, `""`, `{}` | A plain Ingress to the site instead, for clusters without Routes.                                                                                                                                                                                                                                                                                                                       |
| `serviceAccount.name`                                                                             | `<release>-foundry-api`                                    | The foundry pod's service account. Team: the pod's IAM role is bound to this name (EKS Pod Identity).                                                                                                                                                                                                                                                                                   |
| `team.workspaceName`                                                                              | `Foundry`                                                  | The install's one workspace.                                                                                                                                                                                                                                                                                                                                                            |
| `team.ownerEmails`                                                                                | `[]`                                                       | Team, required: always owners, never demoted or removed in Foundry, each tied to the first account that signs in with it. Taking one out doesn't demote its person: another owner does, in Settings › Members.                                                                                                                                                                          |
| `team.allowedDomains`                                                                             | `[]`                                                       | Team: emails allowed to sign in; empty allows anyone the identity provider lets in.                                                                                                                                                                                                                                                                                                     |
| `team.oidc.issuer`, `team.oidc.clientId`                                                          | `""`                                                       | Team, required: the identity provider's issuer URL (https) and the app's client ID. Sign-in takes only a verified email (`email_verified`, or on Microsoft Entra the optional claim `xms_edov`).                                                                                                                                                                                        |
| `team.sessionIdle`, `team.sessionMax`                                                             | `12h`, `168h`                                              | Team: a session ends after this long unused, and this long after sign-in.                                                                                                                                                                                                                                                                                                               |
| `aws.region`                                                                                      | `us-east-1`                                                | Team: the region of the bucket, the secrets and RDS.                                                                                                                                                                                                                                                                                                                                    |
| `aws.secrets.connectorKey`                                                                        | `""`                                                       | Team, required: Secrets Manager secret of the connector key, which seals every stored credential. Foundry fills it once, on first start.                                                                                                                                                                                                                                                |
| `aws.secrets.oidcClientSecret`                                                                    | `""`                                                       | Team, required: Secrets Manager secret the customer puts the OIDC client secret in. Sign-in waits until it has a value.                                                                                                                                                                                                                                                                 |
| `aws.secrets.db`                                                                                  | `""`                                                       | Team, required: RDS's own secret for its master user (`manage_master_user_password`).                                                                                                                                                                                                                                                                                                   |
| `aws.secrets.smtpPassword`                                                                        | `""`                                                       | Team, with `mail.username`: Secrets Manager secret the customer puts the SMTP password in. Foundry refuses to start while it has no value.                                                                                                                                                                                                                                              |
| `mysql.external.host`, `port`, `database`, `username`, `tls`                                      | `""`, `3306`, `foundry`, `foundry`, `preferred`            | Team, `host` required: RDS. No password: Foundry reads it from `aws.secrets.db` for each new connection, so RDS's rotation works. `preferred` encrypts without verifying RDS's CA.                                                                                                                                                                                                      |
| `storage.s3.bucket`                                                                               | `""`                                                       | Team, required: the AWS S3 bucket. Its CORS must allow `site.origin` (browsers upload through presigned URLs).                                                                                                                                                                                                                                                                          |
| `telemetry`                                                                                       | `off`                                                      | Local only; team mode is always off.                                                                                                                                                                                                                                                                                                                                                    |
| `mail.host`, `port`, `tls`, `username`, `from`, `to`, `passwordSecret.name`, `passwordSecret.key` | `""`, `""`, `starttls`, `""`, `""`, `""`, `""`, `password` | Email over SMTP, off until `host` is set: only what people asked for (a first draft loaded, an agent's run or pause). `tls` is `starttls`, `tls` or `none` (no username then). Team emails each member at the address their identity provider verified, its password from `aws.secrets.smtpPassword`; local emails `to`, required, its password from the Secret `passwordSecret` names, mounted as the secrets directory's `smtp-password` and read at every send. |
| `ai.provider`, `ai.baseUrl`, `ai.model`                                                           | `none`                                                     | The install's AI default. Team installs leave it `none`: the customer's key is entered in Settings › AI models, never in values.                                                                                                                                                                                                                                                        |
| `persistence.*`                                                                                   |                                                            | `storageClassName`, and disk sizes: `helix` and `work` (both modes), `mysql` and `storage` (local only).                                                                                                                                                                                                                                                                                |
| `agentWork.maxJobBytes`, `keepBytes`                                                              | `3221225472`, `4294967296`                                 | What one load or draft may unpack into `/work`, and what each of the two snapshot caches keeps there. 7 times `maxJobBytes` plus twice `keepBytes` must fit `persistence.work`.                                                                                                                                                                                                         |
| `resources.*`                                                                                     |                                                            | Per container.                                                                                                                                                                                                                                                                                                                                                                          |

Rendering refuses values a mode can't run with: team without owners, an
https origin, the OIDC app, RDS, the bucket, the three secrets or the team
site's image; local on a non-loopback origin or exposed; and mail without a
sender, with a password in the clear, without its password, or (local)
without `mail.to` or on an origin other than `localhost`.

## What team mode needs outside the chart

The customer-installs repository's Terraform (`terraform/foundry-infra`) makes
them in the customer's account:

- RDS MySQL 8.0, with `manage_master_user_password` and `require_secure_transport`;
- an S3 bucket, with CORS for the site's origin;
- an IAM role for the pod (that bucket; read of the three secrets, and of
  `aws.secrets.smtpPassword`'s when mail is on; writing the connector key's),
  bound to `serviceAccount.name` in the install's namespace through an EKS Pod
  Identity association;
- the empty Secrets Manager secrets for the OIDC client secret and the connector key.

The in-cluster Secret the `init-secrets` Job makes holds the site token, the
site's own credential for sign-in, in both modes.

## Checks

```sh
deploy/chart/test.sh
```

lints and renders both modes (`ci/local-values.yaml`, `ci/team-values.yaml`)
and checks what each renders and refuses. CI runs it on every change under
`deploy/`.

## Releasing

1. Publish the images: `foundry-image.yml` and `site-image.yml` (which
   publishes `foundry-site` and `foundry-site-team` together) with
   `release_version`, and the ontology agent's from its repository.
2. Pin them in `values.yaml` (tag and multi-arch digest), with
   `appVersion` the foundry tag, as `local/compose.yaml` pins them.
3. Run `chart.yml` with `chart_version` from the default branch.
4. Record the release in Ryvn (`bin/byoc release <version>` in the
   customer-installs repository) so installs following its channel preview it.

A package's first push to ghcr.io is private: make `foundry-site-team` and
`charts/foundry` public in their package settings once, as the other images are.
