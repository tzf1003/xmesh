import { Agent } from '@earendil-works/pi-agent-core';
import { streamSimple as completions } from '@earendil-works/pi-ai/api/openai-completions';
import { streamSimple as anthropic } from '@earendil-works/pi-ai/api/anthropic-messages';

const maxBody = 2 << 20;
const maxText = 32 << 10;

// The parent supplies a device-selected base URL. Pin the full route, including
// for SDK retries, and bound the decoded stream before the SDK parses SSE.
function transport(endpoint) {
  let sent = false;
  return async (input, init) => {
    const request = new Request(input, init);
    if (sent || request.method !== 'POST' || request.url !== endpoint) throw new Error();
    sent = true;
    const response = await fetch(request, { redirect: 'error' });
    if (!response.ok || !response.body) throw new Error();
    let size = 0;
    const body = response.body.pipeThrough(new TransformStream({
      transform(chunk, controller) {
        size += chunk.byteLength;
        if (size > maxBody) throw new Error();
        controller.enqueue(chunk);
      },
    }));
    return new Response(body, { headers: response.headers, status: response.status });
  };
}

function transcript(history, model) {
  const cost = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 };
  const usage = { ...cost, totalTokens: 0, cost };
  return (history ?? []).flatMap(({ user, assistant }) => [
    { role: 'user', content: user, timestamp: 0 },
    {
      role: 'assistant', content: [{ type: 'text', text: assistant }],
      provider: model.provider, api: model.api, model: model.id,
      stopReason: 'stop', timestamp: 0, usage,
    },
  ]);
}

async function chat({ provider, model: id, baseUrl, apiKey, history, text }) {
  const native = provider === 'anthropic';
  const stream = native ? anthropic : completions;
  const route = native ? '/v1/messages?beta=true' : '/chat/completions';
  const model = {
    id, name: id, provider, baseUrl,
    api: native ? 'anthropic-messages' : 'openai-completions',
    reasoning: false, input: ['text'], contextWindow: 32768, maxTokens: 2048,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    compat: native || provider === 'openai' ? undefined : {
      supportsStore: false, supportsDeveloperRole: false,
      supportsUsageInStreaming: false, maxTokensField: 'max_tokens',
    },
  };
  const send = transport(new URL(baseUrl + route).href);
  const agent = new Agent({
    initialState: {
      model, tools: [], messages: transcript(history, model),
      systemPrompt: 'You are Pi, a text chat assistant. Answer in the language of the user.',
    },
    streamFn: (model, context, opts) => stream(model, context, {
      signal: opts.signal, fetch: send, apiKey, maxTokens: model.maxTokens,
      maxRetries: 0, timeoutMs: 70000, cacheRetention: 'none',
    }),
    finishTurn: () => ({ action: 'end' }),
  });
  let bytes = 0;
  agent.subscribe(event => {
    if (event.type !== 'message_update') return;
    const delta = event.assistantMessageEvent;
    if (delta.type === 'text_delta') bytes += Buffer.byteLength(delta.delta);
    if (bytes > maxText || delta.type === 'toolcall_start') agent.abort();
  });
  // Keep new messages and replayed text in the same plain-string wire format.
  await agent.prompt({ role: 'user', content: text, timestamp: Date.now() });
  const last = agent.state.messages.at(-1);
  if (last?.role !== 'assistant' || last.stopReason !== 'stop' ||
      last.content.some(part => part.type === 'toolCall')) throw new Error();
  const reply = last.content.filter(part => part.type === 'text').map(part => part.text).join('');
  if (!reply.trim() || Buffer.byteLength(reply) > maxText || reply.includes(apiKey)) throw new Error();
  return reply;
}

async function main() {
  const chunks = [];
  let size = 0;
  for await (const chunk of process.stdin) {
    size += chunk.length;
    if (size > 1 << 20) throw new Error();
    chunks.push(chunk);
  }
  const request = JSON.parse(Buffer.concat(chunks).toString('utf8'));
  const text = await chat(request);
  process.stdout.write(JSON.stringify({ text }));
}

// Provider failures may contain request headers, response bodies or prompts.
main().catch(() => { process.exitCode = 1; });
