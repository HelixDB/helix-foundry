import { useId } from "react";
import { Copy, KeyRound, ShieldCheck } from "lucide-react";
import type { S3ConnectorSetup } from "../../../shared/wfe";
import { Button, cx } from "../../kit";
import { External, sqlIdent } from "./connection-guides";
import { Policy, useCopy } from "./connection-s3";
import {
  redshiftEndpoint,
  redshiftPermissionsPolicy,
  redshiftRoleUser,
  s3TrustPolicy,
  splitRedshiftEndpoint,
  type ConnectionForm,
} from "./model";

// The Redshift kind's parts of the connection form: the endpoint (pasted
// whole, it fills its port and database), the schema, and how Helix signs
// in: a database user's password, or an IAM role Helix assumes with the
// workspace's external ID, as S3's role (the kind carries the same setup),
// that may get temporary credentials for the cluster's or workgroup's
// database. A role is offered only where the setup is, and only for
// Amazon's own endpoints, which name the cluster or workgroup.

type RedshiftForm = Extract<ConnectionForm, { kind: "redshift" }>;

export function RedshiftFields({
  form,
  setup,
  editing,
  storedPassword,
  keyFocus,
  onChange,
}: {
  form: RedshiftForm;
  // What a role must trust; missing where role access is off.
  setup?: S3ConnectorSetup | null;
  editing: boolean;
  // The stored connector signs in with a password, so it may stay blank.
  storedPassword: boolean;
  keyFocus: { "data-autofocus"?: string };
  onChange: (patch: Partial<RedshiftForm>) => void;
}) {
  const copy = useCopy(),
    ids = useId(),
    roleOn = !!setup?.principalArn,
    endpoint = redshiftEndpoint(form.host),
    user = redshiftRoleUser(form.roleArn),
    schema = sqlIdent("postgres", form.schema.trim() || "public");
  // A pasted endpoint (host:5439/dev, or a JDBC URL) fills the port and
  // database; it is not split while being typed.
  const split = (value: string) => {
    const parts = splitRedshiftEndpoint(value);
    if (!parts) return false;
    onChange({
      host: parts.host,
      ...(parts.port ? { port: parts.port } : {}),
      ...(parts.database ? { database: parts.database } : {}),
    });
    return true;
  };
  const grants = `CREATE USER ${user} PASSWORD DISABLE;
GRANT USAGE ON SCHEMA ${schema} TO ${user};
GRANT SELECT ON ALL TABLES IN SCHEMA ${schema} TO ${user};
ALTER DEFAULT PRIVILEGES IN SCHEMA ${schema} GRANT SELECT ON TABLES TO ${user};`;
  return (
    <>
      <label className="span2">
        Endpoint
        <input
          required
          autoComplete="off"
          spellCheck={false}
          placeholder="default.123456789012.us-east-1.redshift-serverless.amazonaws.com"
          value={form.host}
          onChange={(e) => onChange({ host: e.target.value })}
          onPaste={(e) => {
            if (split(e.clipboardData.getData("text"))) e.preventDefault();
          }}
          onBlur={(e) => void split(e.target.value)}
        />
      </label>
      <label>
        Database
        <input
          required
          autoComplete="off"
          spellCheck={false}
          placeholder="dev"
          value={form.database}
          onChange={(e) => onChange({ database: e.target.value })}
        />
      </label>
      <label>
        Schema
        <input
          autoComplete="off"
          spellCheck={false}
          placeholder="public"
          value={form.schema}
          onChange={(e) => onChange({ schema: e.target.value })}
        />
      </label>
      <fieldset className="span2 plain-fieldset">
        <legend>Sign in</legend>
        <div className="choice-options provider-options dc-access">
          {(
            [
              [
                "password",
                "Database user",
                "A Redshift user and its password",
                KeyRound,
              ],
              [
                "role",
                "IAM role",
                "Helix assumes a role in your AWS account",
                ShieldCheck,
              ],
            ] as const
          ).map(([value, title, description, Icon]) => (
            <label
              key={value}
              className={cx("choice-card", form.access === value && "selected")}
            >
              <span className="choice-card-icon" aria-hidden="true">
                <Icon strokeWidth={1.5} />
              </span>
              <span className="choice-card-heading">
                <input
                  type="radio"
                  name="redshift-access"
                  value={value}
                  checked={form.access === value}
                  disabled={value === "role" && !roleOn}
                  aria-label={title}
                  aria-describedby={`${ids}-${value}`}
                  onChange={() => onChange({ access: value })}
                />
                <strong>{title}</strong>
              </span>
              <span id={`${ids}-${value}`} className="choice-card-description">
                {description}
              </span>
            </label>
          ))}
        </div>
        {!roleOn && (
          <p className="muted small">
            IAM role sign-in isn’t available here; use a database user.
          </p>
        )}
      </fieldset>
      {form.access === "password" ? (
        <>
          <label>
            Username
            <input
              required
              autoComplete="off"
              spellCheck={false}
              placeholder="foundry_reader"
              value={form.user}
              onChange={(e) => onChange({ user: e.target.value })}
            />
          </label>
          <label>
            Password
            <input
              type="password"
              autoComplete="off"
              spellCheck={false}
              required={!(editing && storedPassword)}
              placeholder={
                editing && storedPassword
                  ? "Leave blank to keep the stored password"
                  : ""
              }
              {...keyFocus}
              value={form.password}
              onChange={(e) => onChange({ password: e.target.value })}
            />
          </label>
        </>
      ) : !setup ? (
        // A stored role where role access is off: shown, never tested.
        <label className="span2">
          Role ARN
          <input readOnly className="hf-mono" value={form.roleArn} />
        </label>
      ) : (
        <>
          <div className="span2">
            <label htmlFor={`${ids}-external-id`}>External ID</label>
            <div className="dc-copy-field">
              <input
                id={`${ids}-external-id`}
                readOnly
                className="hf-mono"
                value={setup.externalId || ""}
              />
              <Button
                size="sm"
                variant="ghost"
                icon={Copy}
                aria-label="Copy external ID"
                onClick={() => void copy(setup.externalId || "", "external ID")}
              >
                Copy
              </Button>
            </div>
            <small className="muted">
              Unique to this workspace. Your role’s trust policy must require
              it.
            </small>
          </div>
          {form.host.trim() && !endpoint && (
            <p role="alert" className="span2 small error-text">
              An IAM role needs the cluster’s or workgroup’s own endpoint,
              ending .redshift.amazonaws.com or
              .redshift-serverless.amazonaws.com. A custom domain signs in with
              a database user.
            </p>
          )}
          <ol className="span2 dc-steps">
            <li>
              In the{" "}
              <External href="https://console.aws.amazon.com/iam/">
                IAM console
              </External>
              , open <strong>Roles</strong> › <strong>Create role</strong>,
              choose <strong>Custom trust policy</strong>, paste this, and
              create the role with no permissions:
              <Policy name="trust policy" json={s3TrustPolicy(setup)} />
            </li>
            <li>
              On the role’s <strong>Permissions</strong> tab, click{" "}
              <strong>Add permissions</strong> ›{" "}
              <strong>Create inline policy</strong> › <strong>JSON</strong> and
              paste this policy, which lets it get temporary credentials for{" "}
              {endpoint?.serverless
                ? "the workgroup"
                : endpoint
                  ? "this database"
                  : "your cluster or workgroup"}{" "}
              and nothing else:
              <Policy
                name="permissions policy"
                json={redshiftPermissionsPolicy(
                  form.host,
                  form.database,
                  form.roleArn,
                )}
              />
            </li>
            <li>
              <label>
                Paste the role’s ARN
                <input
                  required
                  autoComplete="off"
                  spellCheck={false}
                  aria-label="Role ARN"
                  placeholder="arn:aws:iam::123456789012:role/helix-foundry"
                  value={form.roleArn}
                  onChange={(e) => onChange({ roleArn: e.target.value })}
                />
              </label>
            </li>
            <li>
              Redshift signs the role in as the database user{" "}
              <code>{user}</code>. As an administrator, make it and let it read
              the schema:
              <Policy name="grants" json={grants} />
            </li>
          </ol>
        </>
      )}
      <details className="span2 disclosure">
        <summary>Advanced</summary>
        <div className="form-grid">
          <label>
            Port
            <input
              type="number"
              min={1}
              max={65535}
              autoComplete="off"
              placeholder="5439"
              value={form.port}
              onChange={(e) => onChange({ port: e.target.value })}
            />
          </label>
          <label className="span2">
            Cursor columns (optional)
            <textarea
              autoComplete="off"
              spellCheck={false}
              placeholder="orders updated_at"
              value={form.cursorColumns}
              onChange={(e) => onChange({ cursorColumns: e.target.value })}
            />
            <small className="muted">
              One table and its timestamp, date or integer column per line,
              which your application updates on every write: syncs read only the
              rows changed since the last. The table needs a primary key.
            </small>
          </label>
        </div>
      </details>
    </>
  );
}
