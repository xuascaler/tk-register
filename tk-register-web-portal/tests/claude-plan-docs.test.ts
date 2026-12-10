import assert from 'node:assert/strict';
import test from 'node:test';
import { curlExample, lookupResponse, lookupResponseFields, sampleSubmission, submissionFields } from '../src/docs/data.ts';
import { setLanguage, t } from '../src/i18n/index.ts';
import { plans } from '../src/submissions/validation.ts';

test('Claude submission API documentation uses the current upstream contract in both languages', () => {
  const example = curlExample('submit-account', 'https://tk.example.test/tk-register/api/v1');
  const body = JSON.parse(example.split("<<'JSON'\n")[1].split('\nJSON')[0]);
  assert.equal(body.plan, sampleSubmission.plan);
  assert.ok((plans as readonly string[]).includes(body.plan));
  const description = submissionFields.find(field => field.name === 'plan')!.description;
  assert.deepEqual(description.match(/claude\/cc-[a-z-]+/g), [...plans]);
  setLanguage('zh-CN');
  try {
    const translated = t(description);
    assert.notEqual(translated, description);
    assert.deepEqual(translated.match(/claude\/cc-[a-z-]+/g), [...plans]);
  } finally { setLanguage('en-US'); }
});

test('Claude lookup examples preserve historical plan values and document that distinction', () => {
  assert.equal(lookupResponse(7.2).data.plan, 'claude/cc-max-20x');
  const description = lookupResponseFields.find(field => field.name === 'plan')!.description;
  assert.match(description, /Historical records retain their original plan value/);
  setLanguage('zh-CN');
  try { assert.notEqual(t(description), description); } finally { setLanguage('en-US'); }
});
