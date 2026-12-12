import { agyDailyUsageFields, agyDailyUsageResponseFields, agyDailyUsageAccountFields, agyDailyUsageNotes, agyDailyUsageResponse } from './agy-daily-usage-data';
import { agyEditErrors, agyEditExamples, agyEditFields, agyEditNotes, agyEditResponse, agyEditResponseFields } from './agy-edit-data';
import { t, useLanguage } from '../i18n';
import { useEffect, useId, useRef, useState, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react';
import { ArrowLeft, ArrowRight, BookOpen, Check, ChevronRight, Copy, Info, KeyRound, LockKeyhole } from 'lucide-react';
import {
  authenticationFields, curlExample, documentationBaseURL, docSections, docTopics, endpoints,
  authJSONUpdateErrors, authJSONUpdateFields, authJSONUpdateResponse, authJSONUpdateResponseFields,
  dailyUsageErrors, dailyUsageFields, dailyUsageResponse, dailyUsageResponseFields,
  dailyUsageSummaryFields, dailyUsageAccountFields, dailyUsageModelFields,
  lookupErrors, lookupFields, lookupResponse, lookupResponseFields, optionalSubmissionFields,
  agyLookupErrors, agyLookupFields, agyLookupResponse, agyLookupResponseFields, agySnapshotFields,
  agyAuthJSONUpdateResponse,
  snapshotFields, submissionErrors, submissionFields,
  type DocSection, type DocTopic, type EndpointTopic, type ErrorDefinition, type FieldDefinition,
} from './data';
import {
  agySubmissionFields, agyOptionalSubmissionFields, agyAuthenticationFields,
  agySubmissionResponseFields, agySubmissionErrors, agySubmissionResponse,
} from './agy-data';
import { agyAuthJSONUpdateErrors, agyAuthJSONUpdateFields, agyAuthJSONUpdateResponseFields } from './agy-auth-json-data';
import './api-docs.css';
import { errorMessage, request } from '../api';
import { ErrorNotice, Loading } from '../ui';

export type { DocSection, DocTopic } from './data';

export type APIDocumentationProps = {
  topic?: DocTopic;
  section?: DocSection;
  onNavigate: (topic?: DocTopic, section?: DocSection) => void;
  onManageToken: () => void;
};

type Navigation = Pick<APIDocumentationProps, 'onNavigate'>;
type Feedback = { text: string; error: boolean };
type CopyFeedback = (feedback: Feedback) => void;

function documentationHref(topic?: DocTopic, section?: DocSection) {
  return `#/docs${topic ? `/${topic}` : ''}${topic && topic !== 'getting-started' && section && section !== 'parameters' ? `/${section}` : ''}`;
}

function navigateClick(event: MouseEvent<HTMLAnchorElement>, action: () => void) {
  if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  action();
}

function DocLink({ topic, children, className, current, onNavigate }: Navigation & {
  topic?: DocTopic;
  children: ReactNode;
  className?: string;
  current?: boolean;
}) {
  return <a href={documentationHref(topic)} className={className}
    aria-current={current ? 'page' : undefined}
    onClick={event => navigateClick(event, () => onNavigate(topic))}>{children}</a>;
}

function TokenLink({ onManageToken }: Pick<APIDocumentationProps, 'onManageToken'>) {
  return <a className='api-docs-text-link' href='#/account'
    onClick={event => navigateClick(event, onManageToken)}>
    {t("Manage API token")} <ArrowRight aria-hidden='true' />
  </a>;
}

function CopyButton({ text, label, iconOnly = false, onFeedback }: {
  text: string; label: string; iconOnly?: boolean; onFeedback: CopyFeedback;
}) {
  const [copied, setCopied] = useState(false);
  const [copying, setCopying] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => () => { if (timer.current) clearTimeout(timer.current); }, []);
  useEffect(() => { setCopied(false); }, [text]);
  async function copy() {
    setCopying(true);
    try {
      if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable');
      await navigator.clipboard.writeText(text);
      setCopied(true);
      onFeedback({ text: t('{{label}} copied to clipboard.', { label }), error: false });
      if (timer.current) clearTimeout(timer.current);
      timer.current = setTimeout(() => setCopied(false), 2500);
    } catch {
      setCopied(false);
      onFeedback({ text: 'Could not copy automatically. Select the displayed text and copy it manually.', error: true });
    } finally {
      setCopying(false);
    }
  }
  return <button type='button' className={iconOnly ? 'api-docs-icon-button' : 'api-docs-copy-button'}
    onClick={() => void copy()} disabled={copying} aria-label={t('Copy {{label}}', { label: label.toLowerCase() })} title={t('Copy {{label}}', { label: label.toLowerCase() })}>
    {copied ? <Check aria-hidden='true' /> : <Copy aria-hidden='true' />}
    {!iconOnly && <span>{copied ? t("Copied") : t("Copy")}</span>}
  </button>;
}

function CodeBlock({ title, text, onFeedback }: { title: string; text: string; onFeedback: CopyFeedback }) {
  return <div className='api-docs-code-frame'>
    <div className='api-docs-code-heading'><span>{title}</span><CopyButton text={text} label={title} onFeedback={onFeedback} /></div>
    <pre tabIndex={0} aria-label={title}><code>{text}</code></pre>
  </div>;
}

function BaseURL({ baseURL, onFeedback }: { baseURL: string; onFeedback: CopyFeedback }) {
  return <section className='api-docs-base-block' aria-label={t("API base URL")}>
    <h2>{t("Base URL")}</h2>
    <div className='api-docs-endpoint'><code>{baseURL}</code><CopyButton text={baseURL} label={t("Base URL")} iconOnly onFeedback={onFeedback} /></div>
  </section>;
}

function FieldTable({ fields, label, showOptional = false }: { fields: FieldDefinition[]; label: string; showOptional?: boolean }) {
  return <table className='api-docs-table'>
    <caption className='sr-only'>{label}</caption>
    <thead><tr><th scope='col'>{t("Field")}</th><th scope='col'>{t("Description")}</th></tr></thead>
    <tbody>{fields.map(field => <tr key={field.name}>
      <th scope='row'><code>{field.name}</code><span className='api-docs-field-meta'>{field.type}
        {field.required ? <span className='api-docs-required'>{t("Required")}</span> : showOptional ? <span>{t("Optional")}</span> : null}
      </span></th>
      <td>{t(field.description)}</td>
    </tr>)}</tbody>
  </table>;
}

function ErrorTable({ errors }: { errors: ErrorDefinition[] }) {
  return <table className='api-docs-table api-docs-error-table'>
    <caption className='sr-only'>{t("Local HTTP errors and how to handle them")}</caption>
    <thead><tr><th scope='col'>{t("Status / code")}</th><th scope='col'>{t("Meaning and action")}</th></tr></thead>
    <tbody>{errors.map(error => <tr key={error.code}>
      <th scope='row'><span className='api-docs-http-status'>{error.status}</span><code>{error.code}</code></th>
      <td>{t(error.description)}</td>
    </tr>)}</tbody>
  </table>;
}

function EndpointLink({ topic, onNavigate }: Navigation & { topic: EndpointTopic }) {
  const endpoint = endpoints[topic];
  return <DocLink topic={topic} onNavigate={onNavigate} className='api-docs-api-row'>
    <span className={`api-docs-method ${endpoint.method === 'GET' ? 'is-get' : ''}`}>{endpoint.method}</span>
    <span className='api-docs-api-copy'><span className='api-docs-api-title'>{t(endpoint.title)}</span>
      <span className='api-docs-api-description'>{t(endpoint.description)}</span>
      <code className='api-docs-api-path'>{endpoint.path}</code>
    </span>
    <ChevronRight className='api-docs-row-chevron' aria-hidden='true' />
  </DocLink>;
}

function DocumentationIndex({ baseURL, onNavigate, onManageToken, onFeedback }: Navigation & Pick<APIDocumentationProps, 'onManageToken'> & {
  baseURL: string; onFeedback: CopyFeedback;
}) {
  return <>
    <div className='api-docs-guide-strip'>
      <span className='api-docs-guide-icon'><BookOpen aria-hidden='true' /></span>
      <div className='api-docs-guide-copy'><h2>{t("Getting started")}</h2><p>{t("Learn how to authenticate requests and work with rate limits.")}</p></div>
      <DocLink topic='getting-started' onNavigate={onNavigate} className='api-docs-button'>{t("Read guide")} <ArrowRight aria-hidden='true' /></DocLink>
    </div>
    <section className='api-docs-reference' aria-labelledby='api-docs-reference-title'>
      <div className='api-docs-section-heading'><h2 id='api-docs-reference-title'>{t("API reference")}</h2><span>{Object.keys(endpoints).length} {t("endpoints")}</span></div>
      <div className='api-docs-api-list'>
        {docTopics.map(item => item.id === 'getting-started' ? null :
          <EndpointLink key={item.id} topic={item.id} onNavigate={onNavigate} />)}
      </div>
    </section>
    <BaseURL baseURL={baseURL} onFeedback={onFeedback} />
    <div className='api-docs-footer'><span><KeyRound aria-hidden='true' />{t("Use your personal token to access these APIs.")}</span><TokenLink onManageToken={onManageToken} /></div>
  </>;
}

function GettingStarted({ baseURL, onNavigate, onManageToken, onFeedback }: Navigation & Pick<APIDocumentationProps, 'onManageToken'> & {
  baseURL: string; onFeedback: CopyFeedback;
}) {
  return <div className='api-docs-content api-docs-overview'>
    <section className='api-docs-content-block'>
      <div className='api-docs-section-heading'><h2 className='api-docs-detail-title'>{t("Authentication")}</h2><TokenLink onManageToken={onManageToken} /></div>
      <p>{t("Generate your personal API token in")} <strong>{t("Account settings")}</strong>{t(", then send it in the Authorization header of every request.")}</p>
      <CodeBlock title={t("Request headers")} text={'Authorization: Bearer YOUR_TOKEN\nAccept: application/json\nContent-Type: application/json'} onFeedback={onFeedback} />
      <p>{t("Use")} <code>Content-Type: application/json</code> {t("when sending a POST body. GET account lookups have no body.")}</p>
      <p>{t("A token accesses only its user’s accounts, including tokens owned by administrators. It does not grant access to another user’s accounts, administrator settings, or token management.")}</p>
    </section>
    <BaseURL baseURL={baseURL} onFeedback={onFeedback} />
    <section className='api-docs-content-block'>
      <h2>{t("Access and limits")}</h2>
      <p>{t('New tokens include the scopes below. Existing tokens receive Claude Auth JSON update access automatically without changing their value.')}</p>
      <AGYTokenPermissions />
      <AGYAuthJSONTokenPermissions />
      <p>{t(agyEditNotes.permissions)}</p>
      <p>{t("The existing")} <code>accounts:read</code> {t("scope covers both Account lookup and Daily usage. A valid token with this scope already has access to the new endpoint; no new token is needed.")}</p>
      <p>{t('AGY account lookup also uses accounts:read. Existing tokens with this permission can read their own AGY accounts without regeneration or agy:submit access.')}</p>
      <p>{t("Requests using different tokens for the same user share that user’s limits.")}</p>
      <table className='api-docs-table api-docs-limits-table'>
        <caption className='sr-only'>{t("API scopes and per-user rate limits")}</caption>
        <thead><tr><th scope='col'>{t("Endpoint")}</th><th scope='col'>{t("Scope and limit")}</th></tr></thead>
        <tbody>
          <tr><th scope='row'><DocLink topic='submit-account' onNavigate={onNavigate}>{t("Submit account")}</DocLink></th><td><code>claude:submit</code><p>{t("100 requests per minute per user, shared with the web submission form.")}</p></td></tr>
          <tr><th scope='row'><DocLink topic='submit-agy-account' onNavigate={onNavigate}>{t('Submit AGY account')}</DocLink></th><td><code>agy:submit</code><p>{t('100 requests per minute per user, shared with the AGY web form. Separate from Claude submission limits.')}</p></td></tr>
          <tr><th scope='row'><DocLink topic='account-lookup' onNavigate={onNavigate}>{t("Account lookup")}</DocLink></th><td><code>accounts:read</code><p>{t("600 requests per minute per user, separate from the submission limit.")}</p></td></tr>
          <tr><th scope='row'><DocLink topic='agy-account-lookup' onNavigate={onNavigate}>{t('AGY account lookup')}</DocLink></th><td><code>accounts:read</code><p>{t('600 AGY lookup requests per minute per user, separate from Claude lookups and all submission limits.')}</p></td></tr>
          <tr><th scope='row'><DocLink topic='daily-usage' onNavigate={onNavigate}>{t("Daily usage")}</DocLink></th><td><code>accounts:read</code><p>{t("60 requests per minute per user, separate from account lookups and submissions. Up to 100 account identifiers per request.")}</p></td></tr>
          <tr><th scope='row'><DocLink topic='agy-daily-usage' onNavigate={onNavigate}>{t('AGY daily usage')}</DocLink></th><td><code>accounts:read</code><p>{t(agyDailyUsageNotes.limits)}</p></td></tr>
          <tr><th scope='row'><DocLink topic='update-auth-json' onNavigate={onNavigate}>{t("Update Auth JSON")}</DocLink></th><td><code>claude:auth-json:update</code><p>{t("100 requests per minute per user, shared with web Auth JSON updates. Separate from account submissions.")}</p></td></tr>
          <tr><th scope='row'><DocLink topic='update-agy-auth-json' onNavigate={onNavigate}>{t('Update AGY Auth JSON')}</DocLink></th><td><code>agy:auth-json:update</code><p>{t('100 AGY Auth JSON updates per minute per user, separate from Claude updates and all submissions.')}</p></td></tr>
          <tr><th scope='row'><DocLink topic='edit-agy-account' onNavigate={onNavigate}>{t('Edit AGY account')}</DocLink></th><td><code>agy:accounts:edit</code><p>{t('100 AGY edits per minute per user, separate from Claude operations. For rate limits, wait for Retry-After before sending another request.')}</p></td></tr>
        </tbody>
      </table>
      <p>{t("A local")} <code>429 RATE_LIMITED</code> {t("response includes")} <code>Retry-After</code> {t("in seconds. Keep")} <code>X-Request-ID</code> {t("when requesting support. Error codes are listed in each endpoint’s guide.")}</p>
    </section>
    <section className='api-docs-content-block'>
      <h2>{t("Choose the response contract")}</h2>
      <p>{t('Claude submissions return the vendor’s status, content type, and response body, with the vendor name masked in')} <code>alias</code> {t("and any echoed shared credential redacted. Lookups, Daily usage, and Auth JSON updates return TK Register’s")} <code>success</code> / <code>data</code> {t("JSON envelope.")}</p>
      <p>{t('AGY submissions return the TK JSON envelope. HTTP 200 and success: true mean the request was handled; check data.submission.status for the actual submission outcome.')}</p>
      <p>{t("Account lookup reads saved snapshots and does not refresh supplier data. Use the returned collection timestamps when displaying account status or usage.")}</p>
      <p>{t("Daily usage reads saved bills for one completed Beijing calendar day. Account availability is reported separately within a successful batch response; missing bills are not zero-cost bills.")}</p>
      <p>{t("A confirmed Auth JSON update returns")} <code>updated: true</code> {t("with")} <code>refresh_status: not_requested</code>{t(". It does not trigger extra account collections. Status and usage are collected by the existing background schedule. The returned account contains saved database data; it does not prove a post-update collection has completed. The credential write is never repeated automatically.")}</p>
      <p>{t(agyEditNotes.confirmed)}</p>
    </section>
    <div className='api-docs-next-links'>
      {docTopics.map(item => item.id === 'getting-started' ? null :
        <DocLink key={item.id} topic={item.id} onNavigate={onNavigate}>{t(endpoints[item.id].title)} <ArrowRight aria-hidden='true' /></DocLink>)}
    </div>
  </div>;
}

function AGYTokenPermissions() {
  return <>
    <p>{t('AGY submissions require agy:submit. New or regenerated tokens include this scope; older tokens do not gain it automatically. A valid token without this scope receives 403 INSUFFICIENT_SCOPE.')}</p>
    <p>{t('If your token lacks AGY access, regenerate it in Account settings. Regeneration immediately invalidates the old token; update every script that uses it, including existing Claude integrations.')}</p>
  </>;
}

function AGYAuthJSONTokenPermissions() {
  return <p>{t('AGY credential updates require agy:auth-json:update. New tokens include this scope. Existing tokens with agy:submit receive it once without changing their token value. A valid token without update permission receives 403 INSUFFICIENT_SCOPE; check its permissions before retrying.')}</p>;
}

function AGYAuthJSONUpdateParameters({ onNavigate }: Navigation) {
  return <>
    <div className='api-docs-auth-line'><LockKeyhole aria-hidden='true' /><span>{t('Authentication')}</span><code>Authorization: Bearer YOUR_TOKEN</code>
      <DocLink topic='getting-started' onNavigate={onNavigate} className='api-docs-text-link'>{t('View guide')} <ArrowRight aria-hidden='true' /></DocLink>
    </div>
    <section className='api-docs-content-block'><h3>{t('JSON body')}</h3>
      <p>{t('Send only username, account, and auth_json, each once, in one JSON object. Use Content-Type: application/json, keep the body within 3 MiB, and omit query parameters. No Idempotency-Key header is required.')}</p>
      <FieldTable fields={agyAuthJSONUpdateFields} label={t('Required AGY Auth JSON update fields')} />
      <p>{t('Only an accepted AGY account belonging to the token owner can be updated. Administrator or member visibility does not grant permission to update another user’s account. Both identifiers are normalized and matched exactly.')}</p>
    </section>
    <details className='api-docs-disclosure'><summary>{t('Auth JSON field requirements')} <span>auth_json</span></summary>
      <div className='api-docs-disclosure-body'>
        <p>{t('Auth JSON must be an object or a JSON string containing one object, at most 1 MiB. Additional fields inside it are preserved. The fields below are required; token fields are nested inside the token object.')}</p>
        <FieldTable fields={agyAuthenticationFields} label={t('Required AGY Auth JSON fields')} />
      </div>
    </details>
    <section className='api-docs-content-block'><h3>{t('Account eligibility and preserved settings')}</h3>
      <p>{t('The supplier account must be unlocked. When it has a positive platform account ID, its current supplier status must be ban, offline, or login_failed. Other states, including bound_failed with a platform ID, cannot be edited. An account without a positive platform ID can be eligible.')}</p>
      <p>{t('The server reads the current supplier record immediately before updating credentials. It preserves the registration date, plan, plan dates, registration location, and notes from that read. If the registration date is missing, add the actual date through Edit account first. It omits cpa_proxy_url so the existing proxy is retained; no proxy audit is appended. Do not send these settings in the TK request.')}</p>
      <p>{t('This is a read-then-write operation. Concurrent changes made directly on the supplier website cannot be protected by TK’s local account lock.')}</p>
      <AGYAuthJSONTokenPermissions />
    </section>
  </>;
}

function AGYAuthJSONUpdateResponse({ onNavigate, onFeedback, rate }: Navigation & { onFeedback: CopyFeedback; rate: number }) {
  return <>
    <section className='api-docs-content-block'><h3>{t('200 · Credentials updated')}</h3>
      <p>{t('The supplier confirmed the replacement credentials. A background task will synchronize account status, plan, and usage. This response contains only the update result.')}</p>
      <CodeBlock title={t('JSON · Example response')} text={JSON.stringify(agyAuthJSONUpdateResponse(rate), null, 2)} onFeedback={onFeedback} />
    </section>
    <details className='api-docs-disclosure'><summary>{t('Response fields')} <span>data</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={agyAuthJSONUpdateResponseFields} label={t('Fields in Auth JSON update response data')} /></div></details>
    <section className='api-docs-content-block'><h3>{t('Update result')}</h3>
      <p>{t('updated: true confirms the credential write, not an active account or a completed synchronization. Query AGY account lookup later to see saved account data. Do not repeat the credential update to refresh usage.')}</p>
      <DocLink topic='agy-account-lookup' onNavigate={onNavigate} className='api-docs-text-link'>{t('AGY account lookup')} <ArrowRight aria-hidden='true' /></DocLink>
    </section>
    <section className='api-docs-content-block'><h3>{t('Audit and request identifiers')}</h3>
      <CodeBlock title={t('Response header examples')} text={'X-Request-ID: <request identifier>'} onFeedback={onFeedback} />
      <p>{t('Each update appends an operation=update row to agy_account_auth_json_audits before the supplier write. The complete replacement Auth JSON is encrypted. The operation result is recorded on that row; older credential records and submission history are retained.')}</p>
      <p>{t('Audit records are retained internally. The API returns X-Request-ID for support; it does not return audit identifiers or synchronization details.')}</p>
      <p>{t('Credentials are never returned in this API response. An unconfirmed result must be checked before another update. Keep the request ID for support.')}</p>
    </section>
  </>;
}

function AGYAuthJSONUpdateErrors({ onFeedback }: { onFeedback: CopyFeedback }) {
  return <>
    <section className='api-docs-content-block'><h3>{t('Error responses')}</h3>
      <p>{t('Use the HTTP status and code to handle failed requests. Do not depend on exact message wording.')}</p>
      <CodeBlock title={t('JSON · Local error example')} text={JSON.stringify({ success: false, code: 'AUTH_JSON_UPDATE_UNCONFIRMED', message: 'We could not confirm whether the update completed. Check the account before trying again.' }, null, 2)} onFeedback={onFeedback} />
      <ErrorTable errors={agyAuthJSONUpdateErrors} />
      <AGYAuthJSONTokenPermissions />
    </section>
    <section className='api-docs-content-block'><h3>{t('Rate limits and retries')}</h3>
      <p>{t('100 AGY Auth JSON updates per minute per user, separate from Claude updates and all submissions.')}</p>
      <p>{t('A local')} <code>429 RATE_LIMITED</code> {t('response includes a')} <code>Retry-After</code> {t('header and JSON')} <code>retry_after</code> {t('value, both in seconds. Wait for this duration before sending another request.')}</p>
      <p>{t('Do not automatically retry credential writes. A timeout or connection loss after sending the write can leave the result unknown. Check the account before a manual retry. After a successful update, account synchronization runs in the background; do not repeat the update to trigger it.')}</p>
    </section>
  </>;
}

function AGYParameters({ onNavigate }: Navigation) {
  return <>
    <div className='api-docs-auth-line'><LockKeyhole aria-hidden='true' /><span>{t('Authentication')}</span><code>Authorization: Bearer YOUR_TOKEN</code>
      <DocLink topic='getting-started' onNavigate={onNavigate} className='api-docs-text-link'>{t('View guide')} <ArrowRight aria-hidden='true' /></DocLink>
    </div>
    <section className='api-docs-content-block'><h3>{t('JSON body')}</h3>
      <p>{t('Send one JSON object with Content-Type: application/json. The request body must be 3 MiB or smaller. Do not add query parameters.')}</p>
      <FieldTable fields={agySubmissionFields} label={t('Required AGY submission fields')} />
      <p>{t('The account belongs to the token owner, including when the owner is an administrator. Supply register_time explicitly. Do not send username, user_id, password, or other unsupported top-level fields.')}</p>
      <p>{t('The server generates a request identifier for every API call. Idempotency-Key is not required and is ignored if supplied.')}</p>
    </section>
    <details className='api-docs-disclosure'><summary>{t('Auth JSON field requirements')} <span>auth_json</span></summary>
      <div className='api-docs-disclosure-body'>
        <p>{t('Auth JSON must be an object or a JSON string containing one object, at most 1 MiB. Additional fields inside it are preserved. The fields below are required; token fields are nested inside the token object.')}</p>
        <FieldTable fields={agyAuthenticationFields} label={t('Required AGY Auth JSON fields')} />
      </div>
    </details>
    <details className='api-docs-disclosure'><summary>{t('Optional parameters')}</summary>
      <div className='api-docs-disclosure-body'><FieldTable fields={agyOptionalSubmissionFields} label={t('Optional AGY submission fields')} showOptional /></div>
    </details>
    <section className='api-docs-content-block'><h3>{t('AGY token access')}</h3><AGYTokenPermissions /></section>
  </>;
}

function AGYSubmissionResponse({ onFeedback }: { onFeedback: CopyFeedback }) {
  return <>
    <section className='api-docs-content-block'><h3>{t('Check the submission outcome')}</h3>
      <p><strong>{t('HTTP 200 and success: true do not mean the upstream accepted the account.')}</strong> {t('Treat the submission as accepted only when data.submission.status is accepted. Acceptance does not mean the account is active.')}</p>
      <p>{t('The examples below show selected fields. The full response also includes submission metadata and sanitized execution details. Credential values are not returned.')}</p>
      <CodeBlock title={t('JSON · Accepted response excerpt')} text={JSON.stringify(agySubmissionResponse('accepted'), null, 2)} onFeedback={onFeedback} />
      <ul className='api-docs-bullets'>
        <li><code>accepted</code> — {t('The upstream returned a valid Return ID and alias. Account status is collected separately.')}</li>
        <li><code>failed</code> — {t('The attempt failed, either before sending or because the upstream explicitly rejected it. Review the execution code and message before a manual retry.')}</li>
        <li><code>unknown</code> — {t('The upstream outcome could not be confirmed. Check Submission history or contact an administrator; do not submit the account again.')}</li>
        <li><code>running</code> — {t('The submission has not finished. Check Submission history instead of starting another submission.')}</li>
      </ul>
    </section>
    <details className='api-docs-disclosure'><summary>{t('Failed and unconfirmed responses')} <span>HTTP 200</span></summary>
      <div className='api-docs-disclosure-body'>
        <p>{t('An upstream rejection or unconfirmed result can still return HTTP 200 from TK. Inspect data.submission.status and data.executions; an upstream HTTP status, when available, is stored in executions[].http_status.')}</p>
        <CodeBlock title={t('JSON · Failed response excerpt')} text={JSON.stringify(agySubmissionResponse('failed'), null, 2)} onFeedback={onFeedback} />
        <CodeBlock title={t('JSON · Unknown response excerpt')} text={JSON.stringify(agySubmissionResponse('unknown'), null, 2)} onFeedback={onFeedback} />
      </div>
    </details>
    <section className='api-docs-content-block'><h3>{t('Submission history and identifiers')}</h3>
      <FieldTable fields={agySubmissionResponseFields} label={t('AGY submission response fields')} />
      <p>{t('X-Submission-ID identifies the local submission record. remote_id is the upstream Return ID, not the platform account ID obtained by later account synchronization.')}</p>
      <p>{t('Public aliases use the same server-side masking as AGY history, for example agy-xxxx-20261210001. The original alias suffix is preserved.')}</p>
    </section>
    <section className='api-docs-content-block'><h3>{t('After acceptance')}</h3>
      <p>{t('An accepted API submission appears in AGY Submission history with source api and schedules five background account observations. The first starts no earlier than ten seconds after acceptance. The response does not wait for these observations; they only read account data and never repeat submission.')}</p>
      <p>{t('Use Accounts to view the latest collected status and usage. An accepted submission alone does not guarantee that account binding or synchronization has succeeded.')}</p>
    </section>
  </>;
}

function AGYErrors({ onFeedback }: { onFeedback: CopyFeedback }) {
  return <>
    <section className='api-docs-content-block'><h3>{t('Error responses')}</h3>
      <p>{t('TK authentication, request validation, conflict and persistence errors use a non-2xx HTTP status with success: false and a top-level code. Handle the code rather than depending on exact message wording.')}</p>
      <CodeBlock title={t('JSON · Local error example')} text={JSON.stringify({ success: false, code: 'INVALID_PARAMETERS', message: 'Choose a supported AGY plan.' }, null, 2)} onFeedback={onFeedback} />
      <ErrorTable errors={agySubmissionErrors} />
      <p>{t('The current AGY decoder returns 400 INVALID_REQUEST for request bodies larger than 3 MiB. Oversized or invalid Auth JSON is reported as 400 INVALID_PARAMETERS.')}</p>
      <p>{t('An upstream rejection or unconfirmed result can still return HTTP 200 from TK. Inspect data.submission.status and data.executions; an upstream HTTP status, when available, is stored in executions[].http_status.')}</p>
    </section>
    <section className='api-docs-content-block'><h3>{t('Rate limits and retries')}</h3>
      <p>{t('100 requests per minute per user, shared with the AGY web form. Separate from Claude submission limits.')}</p>
      <p>{t('For a local 429 RATE_LIMITED response, wait for Retry-After or the JSON retry_after value, both in seconds, before another request.')}</p>
      <p>{t('Repeated submissions for an accepted, running or unconfirmed account return 409 instead of replaying the previous result. Changing or omitting Idempotency-Key does not bypass this check.')}</p>
      <p>{t('After an explicit failure, a manual retry creates a new submission record. Do not automatically retry after a timeout, connection loss or unknown result; the account may already exist upstream.')}</p>
      <p>{t('Keep X-Request-ID and X-Submission-ID when available, and check AGY Submission history when asking for support. A result-save error does not prove that the upstream rejected the account.')}</p>
    </section>
  </>;
}

function AGYEditParameters({ onNavigate }: Navigation) {
  return <>
    <div className='api-docs-auth-line'><LockKeyhole aria-hidden='true' /><span>{t('Authentication')}</span><code>Authorization: Bearer YOUR_TOKEN</code><DocLink topic='getting-started' onNavigate={onNavigate} className='api-docs-text-link'>{t('View guide')} <ArrowRight aria-hidden='true' /></DocLink></div>
    <section className='api-docs-content-block'><h3>{t('JSON body')}</h3><p>{t(agyEditNotes.request)}</p><FieldTable fields={agyEditFields} label={t('AGY edit request fields')} showOptional /></section>
    <section className='api-docs-content-block'><h3>{t('Preserved settings and account eligibility')}</h3><p>{t(agyEditNotes.local)}</p><p>{t(agyEditNotes.credentials)}</p><p>{t(agyEditNotes.permissions)}</p></section>
    <details className='api-docs-disclosure'><summary>{t('Auth JSON structure')}</summary><div className='api-docs-disclosure-body'><FieldTable fields={agyAuthenticationFields} label={t('Required AGY Auth JSON fields')} /></div></details>
  </>;
}

function AGYEditResponse({ onNavigate, onFeedback }: Navigation & { onFeedback: CopyFeedback }) {
  return <>
    <section className='api-docs-content-block'><h3>{t('200 · Account edited, synchronization queued')}</h3><p>{t(agyEditNotes.confirmed)}</p><CodeBlock title={t('JSON · Example response')} text={JSON.stringify(agyEditResponse, null, 2)} onFeedback={onFeedback} /><FieldTable fields={agyEditResponseFields} label={t('AGY edit response fields')} /></section>
    <section className='api-docs-content-block'><h3>{t('After the edit')}</h3><p>{t(agyEditNotes.sync)}</p><p>{t(agyEditNotes.plan)}</p><DocLink topic='agy-account-lookup' onNavigate={onNavigate} className='api-docs-text-link'>{t('AGY account lookup')} <ArrowRight aria-hidden='true' /></DocLink></section>
    <section className='api-docs-content-block'><h3>{t('Audit and request identifiers')}</h3><p>{t(agyEditNotes.audit)}</p><CodeBlock title={t('Response header examples')} text={'X-Request-ID: <request identifier>\nX-Account-Edit-Audit-ID: <local edit audit identifier>'} onFeedback={onFeedback} /><p>{t(agyEditNotes.unconfirmed)}</p></section>
  </>;
}

function AGYEditErrors({ onFeedback }: { onFeedback: CopyFeedback }) {
  return <>
    <section className='api-docs-content-block'><h3>{t('Error responses')}</h3><p>{t('Use the HTTP status and code to handle failed requests. Do not depend on exact message wording.')}</p><CodeBlock title={t('JSON · Local error example')} text={JSON.stringify({ success: false, code: 'ACCOUNT_CHANGED', message: 'The account changed before the edit could be sent. Review its current configuration.' }, null, 2)} onFeedback={onFeedback} /><ErrorTable errors={agyEditErrors} /></section>
    <section className='api-docs-content-block'><h3>{t('Rate limits and retries')}</h3><p>{t('100 AGY edits per minute per user, separate from Claude operations. For rate limits, wait for Retry-After before sending another request.')}</p><p>{t(agyEditNotes.retries)}</p></section>
  </>;
}

function AGYDailyParameters({ onNavigate }: Navigation) {
  return <>
    <div className='api-docs-auth-line'><LockKeyhole aria-hidden='true' /><span>{t('Authentication')}</span><code>Authorization: Bearer YOUR_TOKEN</code><DocLink topic='getting-started' onNavigate={onNavigate} className='api-docs-text-link'>{t('View guide')} <ArrowRight aria-hidden='true' /></DocLink></div>
    <section className='api-docs-content-block'><h3>{t('JSON body')}</h3><p>{t('Send exactly these three fields, each once, in one JSON object with')} <code>Content-Type: application/json</code>{t('. The body must be 64 KiB or smaller. Do not add query parameters or unsupported fields.')}</p><FieldTable fields={agyDailyUsageFields} label={t('Required AGY daily usage request fields')} /></section>
    <section className='api-docs-content-block'><h3>{t('Ownership and account order')}</h3><p>{t(agyDailyUsageNotes.ownership)}</p><p>{t('Surrounding whitespace is trimmed and identifiers are matched case-insensitively. Duplicate account identifiers count once in the response, preserving the first occurrence order. The 100-entry input limit is checked before deduplication.')}</p></section>
    <section className='api-docs-content-block'><h3>{t('Collection schedule')}</h3><p>{t(agyDailyUsageNotes.schedule)}</p><p>{t(agyDailyUsageNotes.limits)}</p></section>
  </>;
}

function AGYDailyResponse({ onFeedback, rate }: { onFeedback: CopyFeedback; rate: number }) {
  return <>
    <section className='api-docs-content-block'><h3>{t('200 · Batch result')}</h3><p>{t(agyDailyUsageNotes.models)}</p><CodeBlock title={t('JSON · Totals-only response')} text={JSON.stringify(agyDailyUsageResponse(rate), null, 2)} onFeedback={onFeedback} /><CodeBlock title={t('JSON · Model-cost response')} text={JSON.stringify(agyDailyUsageResponse(rate, true), null, 2)} onFeedback={onFeedback} /></section>
    <details className='api-docs-disclosure'><summary>{t('Response fields')} <span>data</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={agyDailyUsageResponseFields} label={t('AGY daily usage response fields')} /></div></details>
    <details className='api-docs-disclosure'><summary>{t('Summary fields')} <span>data.summary</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={dailyUsageSummaryFields} label={t('Daily usage availability and totals')} /></div></details>
    <details className='api-docs-disclosure'><summary>{t('Account fields')} <span>data.accounts[]</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={agyDailyUsageAccountFields} label={t('AGY daily usage account fields')} /></div></details>
    <details className='api-docs-disclosure'><summary>{t('Model fields')} <span>models / model_totals</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={dailyUsageModelFields} label={t('Per-account and combined model-cost fields')} /></div></details>
    <section className='api-docs-content-block'><h3>{t('Availability and amounts')}</h3><p>{t(agyDailyUsageNotes.missing)}</p><p>{t(agyDailyUsageNotes.amounts)}</p><p>{t('The response reports the configured exchange rate as a string, currently')} <code>{String(rate)}</code> {t('CNY per USD. Each account’s USD total is calculated first; the summary sums these reported account totals. Model USD amounts add up to their account total, and combined model totals sum those account model amounts. Converting the combined CNY total once can differ by a few cents because of per-account rounding.')}</p></section>
  </>;
}

function Parameters({ topic, onNavigate }: Navigation & { topic: EndpointTopic }) {
  if (topic === 'agy-daily-usage') return <AGYDailyParameters onNavigate={onNavigate} />;
  if (topic === 'edit-agy-account') return <AGYEditParameters onNavigate={onNavigate} />;
  if (topic === 'submit-agy-account') return <AGYParameters onNavigate={onNavigate} />;
  if (topic === 'update-agy-auth-json') return <AGYAuthJSONUpdateParameters onNavigate={onNavigate} />;
  if (topic === 'daily-usage') return <>
    <div className='api-docs-auth-line'><LockKeyhole aria-hidden='true' /><span>{t("Authentication")}</span><code>Authorization: Bearer YOUR_TOKEN</code><DocLink topic='getting-started' onNavigate={onNavigate} className='api-docs-text-link'>{t("View guide")} <ArrowRight aria-hidden='true' /></DocLink></div>
    <section className='api-docs-content-block'><h3>{t("JSON body")}</h3>
      <p>{t("Send exactly these three fields, each once, in one JSON object with")} <code>Content-Type: application/json</code>{t(". The body must be 64 KiB or smaller. Do not add query parameters or unsupported fields.")}</p>
      <FieldTable fields={dailyUsageFields} label={t("Required daily usage request fields")} />
    </section>
    <section className='api-docs-content-block'><h3>{t("Ownership and account order")}</h3>
      <p><code>username</code> {t("must match your personal token’s owner. This endpoint does not include sub-users or search other users’ accounts.")}</p>
      <p>{t("Surrounding whitespace is trimmed and identifiers are matched case-insensitively. Duplicate account identifiers count once in the response, preserving the first occurrence order. The 100-entry input limit is checked before deduplication.")}</p>
      <p>{t("A missing account and an account outside your scope both return")} <code>not_found</code> {t("within the batch. An owned account with no saved bill for the date returns")} <code>no_data</code>{t(". Neither case starts a new collection.")}</p>
    </section>
  </>;
  const agyLookup = topic === 'agy-account-lookup';
  const lookup = topic === 'account-lookup' || agyLookup;
  const update = topic === 'update-auth-json';
  return <>
    <div className='api-docs-auth-line'><LockKeyhole aria-hidden='true' /><span>{t("Authentication")}</span><code>Authorization: Bearer YOUR_TOKEN</code>
      <DocLink topic='getting-started' onNavigate={onNavigate} className='api-docs-text-link'>{t("View guide")} <ArrowRight aria-hidden='true' /></DocLink>
    </div>
    <div className='api-docs-content-block'><h3>{lookup ? t("Query parameters") : t("JSON body")}</h3>
      <p>{lookup ? t("Send exactly these two parameters, each once, in the URL query string. Do not send a request body or any other query parameters.") : t("Send one JSON object with Content-Type: application/json. The request body must be 3 MiB or smaller. Do not add query parameters.")}</p>
      <FieldTable fields={agyLookup ? agyLookupFields : lookup ? lookupFields : update ? authJSONUpdateFields : submissionFields} label={lookup ? t("Required lookup query parameters") : update ? t("Required Auth JSON update fields") : t("Required submission fields")} />
      {!lookup && !update && <p>{t("String limits use UTF-8 bytes. Submission values are not automatically trimmed; nonempty required strings cannot consist only of whitespace. Omit unused optional fields instead of sending")} <code>null</code>.</p>}
      {update && <p>{t("The server finds your account by user, vendor, and exact normalized account name.")} <code>auth_json.email</code> {t("must match that account after trimming and case normalization. Do not send a supplier record ID, password, plan, or any other top-level field.")}</p>}
    </div>
    {lookup ? <section className='api-docs-content-block'>
      <h3>{t("Exact account matching")}</h3>
      <p>{t("Both identifiers are trimmed and matched case-insensitively. Use the TK Register user’s email for")} <code>username</code> {agyLookup ? t('and the submitted AGY email for') : t("and the submitted Claude login for")} <code>account</code>.</p>
      <p>{t("URL-encode both values, especially email addresses containing")} <code>+</code>{t(". The cURL example uses")} <code>--data-urlencode</code> {t("for this. Aliases, partial matches, and another user’s email are not supported.")}</p>
      {agyLookup && <>
        <p>{t('Only accounts submitted by the token owner can be read. Administrator and member visibility in the website does not expand this API permission. A missing account and an inaccessible account both return 404 ACCOUNT_NOT_FOUND.')}</p>
        <p>{t('AGY account lookup also uses accounts:read. Existing tokens with this permission can read their own AGY accounts without regeneration or agy:submit access.')}</p>
      </>}
    </section> : <>
      <details className='api-docs-disclosure'><summary>{t("Auth JSON field requirements")} <span>{t("13 fields")}</span></summary>
        <div className='api-docs-disclosure-body'><p>{t("Every key below must be present. All required string values except")} <code>id_token</code> {t("must be nonempty. Each listed string is limited to 16,384 UTF-8 bytes; device IDs have the separate limits shown below.")}</p>
          <FieldTable fields={authenticationFields} label={t("Required fields inside auth_json")} />
          <p>{t("Additional fields inside")} <code>auth_json</code> {t("are allowed and forwarded as part of the authentication object.")}</p>
        </div>
      </details>
      {!update && <details className='api-docs-disclosure'><summary>{t("Optional parameters")} <span>{t("7 fields")}</span></summary>
        <div className='api-docs-disclosure-body'><FieldTable fields={optionalSubmissionFields} label={t("Optional submission fields")} showOptional /></div>
      </details>}
      <p className='api-docs-note'>{update ? t("Only an accepted Claude account belonging to the token owner can be updated. The supplier must currently allow editing. The server verifies the supplier record and preserves its other fields. No new submission is created.") : <>{t("This endpoint is dedicated to Claude. Do not send top-level")} <code>provider</code>, <code>model</code>, <code>account_type</code>{t(", proxy routing fields, or the vendor’s shared Bearer credential. Unsupported top-level fields are rejected.")}</>}</p>
    </>}
  </>;
}

function CurlExample({ topic, baseURL, onFeedback }: { topic: EndpointTopic; baseURL: string; onFeedback: CopyFeedback }) {
  return <>
    <section className='api-docs-content-block'><h3>{topic === 'agy-daily-usage' ? t('Read AGY daily usage') : topic === 'edit-agy-account' ? t('Edit AGY account') : topic === 'update-agy-auth-json' ? t('Update AGY Auth JSON') : topic === 'submit-agy-account' ? t('Submit an AGY account') : topic === 'agy-account-lookup' ? t('Find your submitted AGY account') : topic === 'daily-usage' ? t("Read one day of account bills") : topic === 'account-lookup' ? t("Find your submitted account") : topic === 'update-auth-json' ? t("Replace an account’s Auth JSON") : t("Submit a Claude account")}</h3>
      <p>{t("Set your personal token in your shell, then run the request. All account values and credentials below are placeholders; replace them before use")}{topic === 'submit-account' || topic === 'submit-agy-account' ? t(", including the sample dates") : ''}.</p>
      <CodeBlock title={t("Token environment variable")} text="export TK_REGISTER_API_TOKEN='YOUR_TOKEN'" onFeedback={onFeedback} />
      <CodeBlock title={t("cURL request")} text={curlExample(topic, baseURL)} onFeedback={onFeedback} />
      {topic === 'submit-agy-account' && <p>{t('Use your TK API token in the header and your Google account credentials in auth_json. The account email must match auth_json.id_token_email. No Idempotency-Key header is needed.')}</p>}
      <p>{topic === 'agy-daily-usage' ? t(agyDailyUsageNotes.examples) : topic === 'edit-agy-account' ? t(agyEditNotes.examples) : topic === 'update-agy-auth-json' ? t('This request updates the existing AGY account. username is your TK login email; account must match auth_json.id_token_email. Replace every Google credential and expiry placeholder. The server sends the update once and does not retry automatically. No Idempotency-Key header is required.') : topic === 'agy-account-lookup' ? t('username identifies your TK Register login. account identifies the AGY email you submitted. This GET reads saved data only and does not submit, synchronize, or contact the supplier.') : topic === 'daily-usage' ? t("Replace username with your TK Register email and accounts with your submitted Claude identifiers. Choose yesterday or an earlier date in Beijing time. The POST reads saved daily bills only; it does not submit accounts or fetch new bills.") : topic === 'account-lookup' ? t("username identifies your TK Register login. account identifies the Claude account you submitted. This request reads saved data only.") : topic === 'update-auth-json' ? t("This changes the account’s credentials at the supplier. username is your TK Register email; account and auth_json.email identify the Claude account. Replace every credential placeholder and sample timestamp. TK Register sends the write once and does not automatically retry it.") : t("The request sends account credentials and can create a real vendor submission. TK Register does not retry the request automatically.")}</p>
    </section>
    {topic === 'edit-agy-account' && agyEditExamples.map(example => <details key={example.title} className='api-docs-disclosure'><summary>{t(example.title)}</summary><div className='api-docs-disclosure-body'><CodeBlock title={t(example.title)} text={JSON.stringify(example.body, null, 2)} onFeedback={onFeedback} /></div></details>)}
    <details className='api-docs-disclosure'><summary>{t("Using a self-signed certificate")}</summary><div className='api-docs-disclosure-body'><p>{t("The examples use normal TLS certificate verification. For a deployment whose self-signed certificate you intentionally trust, you can add")} <code>--insecure</code> {t("to cURL. Omit this option when using a trusted certificate.")}</p></div></details>
  </>;
}

function CurrencyDocumentation({ children }: { children: (rate: number) => ReactNode }) {
  const [rate, setRate] = useState<number | null>(null);
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    setRate(null);
    setError('');
    request<{ exchange_rate_cny_per_usd: number }>('/exchange-rate', { signal: controller.signal })
      .then(data => {
        const value = data.exchange_rate_cny_per_usd;
        if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) throw new Error('Could not load the exchange rate.');
        if (!controller.signal.aborted) setRate(value);
      })
      .catch(cause => { if (!controller.signal.aborted) setError(errorMessage(cause)); });
    const refresh = () => setAttempt(value => value + 1);
    window.addEventListener('focus', refresh);
    return () => { controller.abort(); window.removeEventListener('focus', refresh); };
  }, [attempt]);
  if (error) return <><ErrorNotice>{error}</ErrorNotice><button type='button' className='button pale' onClick={() => setAttempt(value => value + 1)}>{t("Try again")}</button></>;
  if (rate === null) return <Loading label={t("Loading response documentation…")} />;
  return children(rate);
}

function LookupResponse({ onFeedback, rate, agy = false }: { onFeedback: CopyFeedback; rate: number; agy?: boolean }) {
  return <>
    <section className='api-docs-content-block'><h3>{t("200 · Account found")}</h3>
      <p>{t("Returns the latest saved account data. IDs are strings. A successful lookup means the local account was found; it does not mean the vendor account is active.")}</p>
      <CodeBlock title={t("JSON · Example response")} text={JSON.stringify(agy ? agyLookupResponse(rate) : lookupResponse(rate), null, 2)} onFeedback={onFeedback} />
      {agy && <p>{t('remote_id is the Return ID received when submitting the AGY account. platform_account_id is the separate platform ID obtained during synchronization. All IDs are strings; this lookup does not return an alias.')}</p>}
    </section>
    <details className='api-docs-disclosure'><summary>{t("Response fields")} <span>data</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={agy ? agyLookupResponseFields : lookupResponseFields} label={t("Fields in response data")} /></div></details>
    <details className='api-docs-disclosure'><summary>{t("Snapshot fields")} <span>data.snapshot</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={agy ? agySnapshotFields(rate) : snapshotFields(rate)} label={t("Fields in the saved snapshot")} /></div></details>
    <section className='api-docs-content-block'><h3>{t("Freshness and missing data")}</h3>
      <ul className='api-docs-bullets'>
        <li><strong>{t("No collection yet:")}</strong> <code>snapshot</code> {t("is")} <code>null</code>{t(". Show unavailable values as “—”; do not infer zero.")}</li>
        <li><strong>{t("A later collection fails:")}</strong> {t("the current lifetime’s last successful snapshot is retained.")} <code>last_error</code> {t("and")} <code>last_attempt_at</code> {t("describe the latest attempt.")}</li>
        <li><strong>{t("A missing metric:")}</strong> {t("the field is")} <code>null</code>{t(". A measured zero remains")} <code>0</code>{t(", such as")} <code>0%</code> {t("or")} <code>0.00 $</code>.</li>
        <li><strong>{t("Collection time:")}</strong> {t("use")} <code>last_success_at</code> {t("and")} <code>snapshot.collected_at</code> {t("to show when displayed values were collected.")}</li>
      </ul>
      <p>{t("Repeating a lookup does not make the snapshot newer. A new accepted vendor identity or plan can start a new account lifetime; older snapshots are not returned as its latest data.")}</p>
      <p>{t("This endpoint returns one saved snapshot, not a historical time series or billing query. Token totals and spend are cumulative, not the amount used since your previous request.")}</p>
      {agy && <p>{t('An owned AGY account can be found even when its latest submission failed. submission_status describes that submission; snapshot.account_status describes the saved supplier status. An account without a successful collection returns snapshot: null.')}</p>}
      <p>{t("The response excludes passwords,")} <code>auth_json</code>{t(", personal tokens, and vendor credentials.")}</p>
    </section>
  </>;
}

function DailyUsageResponse({ onFeedback, rate }: { onFeedback: CopyFeedback; rate: number }) {
  return <>
    <section className='api-docs-content-block'><h3>{t("200 · Batch result")}</h3>
      <p>{t("A valid batch returns HTTP 200 even when some or all accounts have no available bill. Inspect each account’s")} <code>status</code> {t("and")} <code>summary.status</code>{t(". The example includes a bill, a saved zero-cost bill, an owned account without data, and a missing or inaccessible account.")}</p>
      <CodeBlock title={t("JSON · Totals-only response")} text={JSON.stringify(dailyUsageResponse(rate), null, 2)} onFeedback={onFeedback} />
      <p><code>model_costs_enabled</code> {t("is controlled by an administrator’s API setting and defaults to false. When false, every")} <code>models</code> {t("field and the top-level")} <code>model_totals</code> {t("field are omitted. Account totals remain available.")}</p>
    </section>
    <details className='api-docs-disclosure'><summary>{t("Response with model costs enabled")}</summary><div className='api-docs-disclosure-body'><CodeBlock title={t("JSON · Model-cost response")} text={JSON.stringify(dailyUsageResponse(rate, true), null, 2)} onFeedback={onFeedback} /></div></details>
    <details className='api-docs-disclosure'><summary>{t("Response fields")} <span>data</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={dailyUsageResponseFields} label={t("Fields in daily usage response data")} /></div></details>
    <details className='api-docs-disclosure'><summary>{t("Summary fields")} <span>data.summary</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={dailyUsageSummaryFields} label={t("Daily usage availability and totals")} /></div></details>
    <details className='api-docs-disclosure'><summary>{t("Account fields")} <span>data.accounts[]</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={dailyUsageAccountFields} label={t("Daily usage account result fields")} /></div></details>
    <details className='api-docs-disclosure'><summary>{t("Model fields")} <span>models / model_totals</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={dailyUsageModelFields} label={t("Per-account and combined model-cost fields")} /></div></details>
    <section className='api-docs-content-block'><h3>{t("Availability and amounts")}</h3>
      <ul className='api-docs-bullets'>
        <li><code>complete</code>{t(": every unique requested account has an available bill, including known zero-cost bills.")}</li>
        <li><code>partial</code>{t(": at least one account has a bill and at least one has")} <code>no_data</code> {t("or")} <code>not_found</code>.</li>
        <li><code>no_data</code>{t(": no accounts have available bills. Both summary amount fields are")} <code>null</code>{t(", even when every account is")} <code>not_found</code>.</li>
      </ul>
      <p>{t("Amounts are decimal strings: CNY has eight decimal places and USD has two.")} <code>null</code> {t("means unavailable; a saved zero is")} <code>"0.00000000"</code> / <code>"0.00"</code>{t(". Use decimal arithmetic when processing amounts.")}</p>
      <p>{t("The response reports the configured exchange rate as a string, currently")} <code>{String(rate)}</code> {t("CNY per USD. Each account’s USD total is calculated first; the summary sums these reported account totals. Model USD amounts add up to their account total, and combined model totals sum those account model amounts. Converting the combined CNY total once can differ by a few cents because of per-account rounding.")}</p>
      <p>{t("When model costs are enabled,")} <code>no_data</code> {t("and")} <code>not_found</code> {t("accounts have empty")} <code>models</code> {t("arrays. If no accounts have data,")} <code>model_totals</code> {t("is also empty. Requests never return credentials or start supplier queries.")}</p>
    </section>
  </>;
}

function SubmissionResponse({ onFeedback }: { onFeedback: CopyFeedback }) {
  return <>
    <section className='api-docs-content-block'><h3>{t("Vendor response")}</h3>
      <p>{t("When the vendor returns a complete response of 256 KiB or less, TK Register passes through its HTTP status, content type, and body without adding a JSON envelope. If the shared vendor credential is echoed in that body, it is redacted.")}</p>
      <p>{t("The vendor name in the top-level")} <code>alias</code> {t("string is replaced with")} <code>xxxxx</code>{t(", matching the account history display. This does not change the account ID or other business fields.")}</p>
      <p>{t("There is no fixed TK Register success body for this endpoint. Read the vendor’s response to determine the result. A complete vendor error response, including a duplicate-account error, is passed through in the same way.")}</p>
      <CodeBlock title={t("Response header examples")} text={'X-Request-ID: <request identifier>\nX-Submission-ID: <local submission identifier>'} onFeedback={onFeedback} />
    </section>
    <section className='api-docs-content-block'><h3>{t("Submission history and identifiers")}</h3>
      <p>{t("After validation and duplicate checks pass and execution starts, the attempt is saved in your Submission history.")} <code>X-Submission-ID</code> {t("identifies that local record and is only returned after the record exists. It is different from the vendor’s account ID.")}</p>
      <p><code>X-Request-ID</code> {t("identifies the request for troubleshooting. Keep both headers when available.")}</p>
      <p>{t("An HTTP 2xx response alone does not prove the account was accepted. If the vendor’s complete response has no valid account ID, it is still passed through, but the local attempt is marked")} <code>unknown</code>{t(". An accepted submission also does not mean the account is active.")}</p>
      <p>{t("A newly accepted browser or API submission queues five account-collection rounds. The first starts no earlier than ten seconds after acceptance; the next starts ten seconds after the previous round completes, even when that round succeeded. Your submission response does not wait. These rounds only read account data; they never repeat account creation.")}</p>
      <p>{t("Each successful round updates saved status, usage, and spend in Accounts and account lookup; failures retain the last successful data. A busy lock postpones the job five seconds without consuming a round. Known supplier cooldowns and login-lock waits also defer without consuming a round; an actual failed request counts. Supplier website login must be configured. Manual Sync and the default 300-second schedule remain separate from these five rounds.")}</p>
    </section>
    <section className='api-docs-content-block'><h3>{t("Timeouts and retries")}</h3>
      <p>{t("A timeout or connection failure can leave the remote outcome unconfirmed. The local attempt remains")} <code>unknown</code>{t(", and you may retry manually. Each retry that passes validation and duplicate checks starts a new submission record; the earlier attempt is retained.")}</p>
      <p>{t("The system does not automatically retry account creation. Accepted or currently running submissions for the same user, vendor, and account continue to block duplicates. Check Submission history before deciding whether to submit again.")}</p>
    </section>
  </>;
}

function AuthJSONUpdateResponse({ onNavigate, onFeedback, rate }: Navigation & { onFeedback: CopyFeedback; rate: number }) {
  return <>
    <section className='api-docs-content-block'><h3>{t("200 · Credentials updated")}</h3>
      <p>{t("The supplier confirmed the replacement credentials. No extra collection is started or queued. Status, usage, and spend continue to be collected by the existing background schedule. The example contains saved database data collected before the credential change.")}</p>
      <CodeBlock title={t("JSON · Example response")} text={JSON.stringify(authJSONUpdateResponse(rate), null, 2)} onFeedback={onFeedback} />
    </section>
    <details className='api-docs-disclosure'><summary>{t("Response fields")} <span>data</span></summary><div className='api-docs-disclosure-body'><FieldTable fields={authJSONUpdateResponseFields} label={t("Fields in Auth JSON update response data")} /></div></details>
    <section className='api-docs-content-block'><h3>{t("Handle the two outcomes separately")}</h3>
      <p><code>updated: true</code> {t("confirms the credential change. The response has")} <code>refresh_status: not_requested</code>{t(", meaning this operation does not start account collection. It does not guarantee the supplier account is active. The response does not change after it has been returned.")}</p>
      <p>{t("The page keeps its latest collected account status, including Offline. The existing background collector remains responsible for later status, usage, and spend updates.")}</p>
      <p>{t("If local readback fails,")} <code>account</code> {t("is null. This does not undo the confirmed credential change or start an extra collection.")}</p>
      <p>{t("The returned")} <code>account</code> {t("follows the")} <DocLink topic='account-lookup' onNavigate={onNavigate} className='api-docs-text-link'>{t("Account lookup")}</DocLink> {t("response contract, including snapshot currency and USD conversion fields. Use")} <code>last_success_at</code> {t("and")} <code>snapshot.collected_at</code> {t("to distinguish fresh data from retained data.")}</p>
      <p>{t("Read account lookup later for saved collection results and timestamps. Lookup does not start collection. Do not repeat the credential update to refresh account data. The browser Auth JSON editor also leaves collection to the existing background schedule.")}</p>
    </section>
    <section className='api-docs-content-block'><h3>{t("Audit and request identifiers")}</h3>
      <CodeBlock title={t("Response header examples")} text={'X-Request-ID: <request identifier>\nX-Auth-JSON-Audit-ID: <local update audit identifier>'} onFeedback={onFeedback} />
      <p>{t("An audit record is created after authorization, validation, and lock acquisition, before the supplier write starts. Its ID is returned as")} <code>data.audit_id</code> {t("on success and in")} <code>X-Auth-JSON-Audit-ID</code> {t("whenever that record exists, including failed or unconfirmed updates.")}</p>
      <p>{t("The audit records the actor, owner, vendor, account, API token reference and revision, request ID, update outcome, and refresh outcome. It does not store the replacement Auth JSON or any token plaintext. Existing submission history is unchanged.")}</p>
      <p>{t("The update audit records that no extra refresh was requested. Historical audit records may still contain outcomes for refreshes queued by earlier versions.")}</p>
      <p>{t("Errors rejected before an update begins have no update audit ID. Keep the request ID and audit ID, when available, for support.")}</p>
    </section>
  </>;
}

function Errors({ topic, onFeedback }: { topic: EndpointTopic; onFeedback: CopyFeedback }) {
  if (topic === 'daily-usage' || topic === 'agy-daily-usage') return <>
    <section className='api-docs-content-block'><h3>{t("Error responses")}</h3>
      <p>{t("Use the HTTP status and error code; message wording can change. Request-level validation or authentication failures use this error envelope. Individual")} <code>no_data</code> {t("and")} <code>not_found</code> {t("account results use the successful HTTP 200 response instead.")}</p>
      <CodeBlock title={t("JSON · Local error example")} text={JSON.stringify({ success: false, code: 'INVALID_DATE', message: 'Choose yesterday or an earlier date in Asia/Shanghai.' }, null, 2)} onFeedback={onFeedback} />
      <ErrorTable errors={dailyUsageErrors} />
    </section>
    <section className='api-docs-content-block'><h3>{t("Rate limits and retries")}</h3>
      <p>{t("The limit is 60 requests per minute per user, separate from account lookup and submission limits. A")} <code>429 RATE_LIMITED</code> {t("response includes")} <code>Retry-After</code> {t("and JSON")} <code>retry_after</code>{t(", both in seconds. Wait that long before another request.")}</p>
    </section>
  </>;
  const agyLookup = topic === 'agy-account-lookup';
  const lookup = topic === 'account-lookup' || agyLookup;
  const update = topic === 'update-auth-json';
  const example = lookup ? { success: false, code: 'ACCOUNT_NOT_FOUND', message: 'The account could not be found.' } : update ? { success: false, code: 'AUTH_JSON_UPDATE_UNCONFIRMED', message: 'We could not confirm whether the update completed. Check the account before trying again.' } : { success: false, code: 'INVALID_PARAMETERS', message: 'Choose a supported Claude plan.' };
  return <>
    <section className='api-docs-content-block'><h3>{lookup || update ? t("Error responses") : t("Local errors and vendor errors")}</h3>
      <p>{lookup || update ? t("Use the HTTP status and code to handle failed requests. Do not depend on exact message wording.") : t("Local authentication, validation, configuration, and connection errors use the envelope below. Complete vendor error responses use the vendor’s own status and body instead, with shared credentials redacted if echoed.")}</p>
      <CodeBlock title={t("JSON · Local error example")} text={JSON.stringify(example, null, 2)} onFeedback={onFeedback} />
      <ErrorTable errors={agyLookup ? agyLookupErrors : lookup ? lookupErrors : update ? authJSONUpdateErrors : submissionErrors} />
      {update && <p>{t("Existing tokens receive")} <code>claude:auth-json:update</code> {t("automatically. If a valid token still receives")} <code>403 INSUFFICIENT_SCOPE</code>{t(", ask an administrator to check its permissions. This feature does not require token regeneration.")}</p>}
    </section>
    <section className='api-docs-content-block'><h3>{t("Rate limits and retries")}</h3>
      {agyLookup && <p>{t('600 AGY lookup requests per minute per user, separate from Claude lookups and all submission limits.')} {t('Different tokens for the same user share the AGY lookup limit. Regenerating a token does not reset the current window.')}</p>}
      <p>{t("A local")} <code>429 RATE_LIMITED</code> {t("response includes a")} <code>Retry-After</code> {t("header and JSON")} <code>retry_after</code> {t("value, both in seconds. Wait for this duration before sending another request.")}{topic === 'submit-account' && t(" A vendor 429 response is passed through and does not guarantee these retry fields.")}</p>
      {update && <p><code>429 SUPPLIER_RATE_LIMITED</code> {t("means the write has not started because supplier access must wait. It includes the same retry fields, plus")} <code>retry_stage</code>: <code>login</code> {t("for a login cooldown,")} <code>accounts</code> {t("for an account-query cooldown, or")} <code>login_lock</code> {t("while another request is logging in. Login and query waits are handled separately; a query cooldown does not discard a valid supplier session.")}</p>}
      <p>{lookup ? t("Lookups can be retried with a delay after transient connection errors or 503 responses because they do not create submissions or query the vendor. A 200 response with last_error describes a saved collection failure; polling repeatedly will not repair it.") : update ? t("Do not automatically retry credential writes. A timeout or connection loss after sending the write can leave the audit result unknown. Check the account before a manual retry. Credential updates do not trigger extra collection; status and usage remain the responsibility of the existing background schedule.") : t("Do not automatically retry submissions. A connection failure or timeout does not prove the vendor did not receive your account. Review Submission history before a manual retry.")}</p>
      <p>{t("Keep")} <code>X-Request-ID</code>{lookup ? '' : update ? t(" and, when present, X-Auth-JSON-Audit-ID") : t(" and, when present, X-Submission-ID")} {t("when requesting support.")}</p>
    </section>
  </>;
}

function EndpointDocumentation({ topic, section, baseURL, onNavigate, onFeedback }: Navigation & {
  topic: EndpointTopic; section: DocSection; baseURL: string; onFeedback: CopyFeedback;
}) {
  const endpoint = endpoints[topic];
  const tabPrefix = useId();
  const tabs = useRef<(HTMLButtonElement | null)[]>([]);
  function onTabKey(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    let next: number;
    if (event.key === 'ArrowRight') next = (index + 1) % docSections.length;
    else if (event.key === 'ArrowLeft') next = (index + docSections.length - 1) % docSections.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = docSections.length - 1;
    else return;
    event.preventDefault();
    tabs.current[next]?.focus();
    onNavigate(topic, docSections[next].id);
  }
  return <>
    <header className='api-docs-detail-heading'><h2 className='api-docs-detail-title'>{t(endpoint.title)}</h2><p>{t(endpoint.description)}</p></header>
    <div className='api-docs-endpoint'><span className={`api-docs-method ${endpoint.method === 'GET' ? 'is-get' : ''}`}>{endpoint.method}</span>
      <code>{endpoint.path}</code><CopyButton text={baseURL + endpoint.path} label={t("Full endpoint URL")} iconOnly onFeedback={onFeedback} />
    </div>
    <p className='api-docs-base-caption'>{t("Base URL ·")} <code>{baseURL}</code></p>
    <div className='api-docs-meta'><span>{t("Scope")} <code>{endpoint.scope}</code></span><span>{t(endpoint.limit)} {t("per user")}{topic === 'submit-account' || topic === 'submit-agy-account' || topic === 'update-auth-json' ? t(" · shared with the web form") : ''}</span></div>
    <div className='api-docs-info'><Info aria-hidden='true' /><p>{t(endpoint.note)}</p></div>
    <div className='api-docs-tabs' role='tablist' aria-label={t("Endpoint documentation sections")}>
      {docSections.map((tab, index) => <button key={tab.id} type='button' role='tab'
        id={`${tabPrefix}-tab-${tab.id}`} aria-controls={`${tabPrefix}-panel-${tab.id}`}
        aria-selected={section === tab.id} tabIndex={section === tab.id ? 0 : -1}
        ref={element => { tabs.current[index] = element; }}
        onClick={() => onNavigate(topic, tab.id)} onKeyDown={event => onTabKey(event, index)}>{t(tab.label)}</button>)}
    </div>
    {docSections.map(tab => <div key={tab.id} className='api-docs-content' role='tabpanel'
      id={`${tabPrefix}-panel-${tab.id}`} aria-labelledby={`${tabPrefix}-tab-${tab.id}`} hidden={section !== tab.id} tabIndex={0}>
      {section === tab.id && (tab.id === 'parameters' ? <Parameters topic={topic} onNavigate={onNavigate} />
        : tab.id === 'example' ? <CurlExample topic={topic} baseURL={baseURL} onFeedback={onFeedback} />
        : tab.id === 'response' ? topic === 'edit-agy-account' ? <AGYEditResponse onNavigate={onNavigate} onFeedback={onFeedback} /> : topic === 'submit-agy-account' ? <AGYSubmissionResponse onFeedback={onFeedback} /> : topic === 'submit-account' ? <SubmissionResponse onFeedback={onFeedback} /> : <CurrencyDocumentation>{rate => topic === 'agy-daily-usage' ? <AGYDailyResponse rate={rate} onFeedback={onFeedback} /> : topic === 'update-agy-auth-json' ? <AGYAuthJSONUpdateResponse rate={rate} onNavigate={onNavigate} onFeedback={onFeedback} /> : topic === 'daily-usage' ? <DailyUsageResponse rate={rate} onFeedback={onFeedback} /> : topic === 'account-lookup' || topic === 'agy-account-lookup' ? <LookupResponse rate={rate} agy={topic === 'agy-account-lookup'} onFeedback={onFeedback} /> : <AuthJSONUpdateResponse rate={rate} onNavigate={onNavigate} onFeedback={onFeedback} />}</CurrencyDocumentation>
        : topic === 'edit-agy-account' ? <AGYEditErrors onFeedback={onFeedback} /> : topic === 'update-agy-auth-json' ? <AGYAuthJSONUpdateErrors onFeedback={onFeedback} /> : topic === 'submit-agy-account' ? <AGYErrors onFeedback={onFeedback} /> : <Errors topic={topic} onFeedback={onFeedback} />)}
    </div>)}
  </>;
}

export default function APIDocumentation({ topic, section = 'parameters', onNavigate, onManageToken }: APIDocumentationProps) {
  useLanguage();
  const [feedback, setFeedback] = useState<Feedback | null>(null);
  const baseURL = documentationBaseURL(window.location.origin);
  useEffect(() => { setFeedback(null); }, [topic, section]);
  useEffect(() => {
    if (!feedback) return;
    const timeout = setTimeout(() => setFeedback(null), 6000);
    return () => clearTimeout(timeout);
  }, [feedback]);
  return <div className='api-docs'>
    {topic && <DocLink onNavigate={onNavigate} className='api-docs-text-link api-docs-back'><ArrowLeft aria-hidden='true' />{t("API documentation")}</DocLink>}
    <header className='api-docs-page-heading'><div><h1>{t("API documentation")}</h1><p>{topic ? t("Connect your application to TK Register.") : t("Explore every API, with parameters and ready-to-use examples.")}</p></div><span className='api-docs-version'>{topic ? 'v1' : 'REST API · v1'}</span></header>
    {!topic ? <DocumentationIndex baseURL={baseURL} onNavigate={onNavigate} onManageToken={onManageToken} onFeedback={setFeedback} /> : <>
      <nav className='api-docs-topic-nav' aria-label={t("Documentation topics")}>{docTopics.map(item => <DocLink key={item.id} topic={item.id} current={topic === item.id} onNavigate={onNavigate}>{t(item.label)}</DocLink>)}</nav>
      {topic === 'getting-started' ? <GettingStarted baseURL={baseURL} onNavigate={onNavigate} onManageToken={onManageToken} onFeedback={setFeedback} /> : <EndpointDocumentation key={topic} topic={topic} section={section} baseURL={baseURL} onNavigate={onNavigate} onFeedback={setFeedback} />}
    </>}
    <div className={`api-docs-feedback${feedback?.error ? ' is-error' : ''}`} role={feedback?.error ? 'alert' : 'status'} aria-live={feedback?.error ? 'assertive' : 'polite'} aria-atomic='true'>{feedback?.text ? t(feedback.text) : ''}</div>
  </div>;
}
