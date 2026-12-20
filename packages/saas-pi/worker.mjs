import { Agent } from '@earendil-works/pi-agent-core';
import { streamSimple as completions } from '@earendil-works/pi-ai/api/openai-completions';
import { streamSimple as anthropic } from '@earendil-works/pi-ai/api/anthropic-messages';
import { streamSimple as responses } from '@earendil-works/pi-ai/api/openai-responses';
import { streamSimple as google } from '@earendil-works/pi-ai/api/google-generative-ai';

const maxBody = 2 << 20;
const maxText = 32 << 10;

// The parent supplies a device-selected base URL. Pin the full route, including
// for SDK retries, and bound the decoded stream before the SDK parses SSE.
function transport(endpoint, api, authenticated, onComplete) {
  let sent = false;
  return async (input, init) => {
    let request = new Request(input, init);
    if (sent || request.method !== 'POST' || request.url !== endpoint) throw new Error();
    sent = true;
    if (!authenticated) {
      for (const name of ['authorization', 'x-api-key', 'x-goog-api-key']) request.headers.delete(name);
    }
    // Reuse the SDK's history, sampling and provider-specific reasoning payload.
    if (onComplete) {
      const payload = await request.json();
      let url = endpoint;
      if (api === 'google-generative-ai') {
        url = endpoint.replace(/:streamGenerateContent\?alt=sse$/, ':generateContent');
      } else {
        payload.stream = false;
        delete payload.stream_options;
      }
      request.headers.delete('content-length');
      request.headers.set('accept', 'application/json');
      request = new Request(url, {
        method: 'POST', headers: request.headers, signal: request.signal, body: JSON.stringify(payload),
      });
    }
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
    const bounded = new Response(body, { headers: response.headers, status: response.status });
    if (!onComplete) return bounded;
    onComplete(completeText(api, await bounded.json()));
    // The single JSON response is complete. Close the adapter's SSE reader.
    return new Response('', { headers: { 'content-type': 'text/event-stream' } });
  };
}

function completeText(api, data) {
  if (data.error) throw new Error();
  switch (api) {
    case 'openai-completions': {
      const { finish_reason, message } = data.choices[0];
      if (finish_reason !== 'stop' || message.role !== 'assistant' ||
          message.tool_calls?.length || message.function_call || message.refusal) throw new Error();
      return message.content;
    }
    case 'openai-responses': {
      if (data.status !== 'completed') throw new Error();
      return data.output.flatMap(item => {
        if (item.type === 'reasoning') return [];
        if (item.type !== 'message' || item.role !== 'assistant') throw new Error();
        return item.content.map(part => {
          if (part.type !== 'output_text' || typeof part.text !== 'string') throw new Error();
          return part.text;
        });
      }).join('');
    }
    case 'anthropic-messages': {
      if (data.role !== 'assistant' || !['end_turn', 'stop_sequence'].includes(data.stop_reason)) throw new Error();
      return data.content.map(part => {
        if (['thinking', 'redacted_thinking'].includes(part.type)) return '';
        if (part.type !== 'text' || typeof part.text !== 'string') throw new Error();
        return part.text;
      }).join('');
    }
    case 'google-generative-ai': {
      const { finishReason, content } = data.candidates[0];
      if (finishReason !== 'STOP' || content.role !== 'model') throw new Error();
      return content.parts.map(part => {
        if (part.functionCall || typeof part.text !== 'string') throw new Error();
        return part.thought ? '' : part.text;
      }).join('');
    }
    default: throw new Error();
  }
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

async function chat({ provider, protocol, model: id, baseUrl, apiKey, history, text,
  stream: streaming = true, temperature, maxTokens = 2048, contextWindow = 32768, reasoning, timeoutMs = 70000 }) {
  const api = protocol || (provider === 'anthropic' ? 'anthropic-messages' : 'openai-completions');
  const [stream, route] = new Map([
    ['openai-completions', [completions, '/chat/completions']],
    ['openai-responses', [responses, '/responses']],
    ['anthropic-messages', [anthropic, '/v1/messages?beta=true']],
    ['google-generative-ai', [google, `/models/${id}:streamGenerateContent?alt=sse`]],
  ]).get(api);
  const configureReasoning = Boolean(reasoning);
  if (reasoning === 'off') reasoning = undefined;
  const model = {
    id, name: id, provider, baseUrl,
    api,
    reasoning: configureReasoning, input: ['text'], contextWindow, maxTokens,
    thinkingLevelMap: stream === completions || stream === responses ? { off: 'none', xhigh: 'xhigh' } : undefined,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    compat: stream !== completions || provider === 'openai' ? undefined : {
      supportsStore: false, supportsDeveloperRole: false,
      supportsUsageInStreaming: false, maxTokensField: 'max_tokens',
    },
  };
  let reply;
  const send = transport(new URL(baseUrl + route).href, api, Boolean(apiKey),
    streaming ? undefined : text => { reply = text; });
  const agent = new Agent({
    initialState: {
      model, tools: [], messages: transcript(history, model),
      systemPrompt: 'You are Pi, a text chat assistant. Answer in the language of the user.',
    },
    streamFn: (model, context, opts) => stream(model, context, {
      signal: opts.signal, fetch: send, apiKey: apiKey || 'anonymous', maxTokens: model.maxTokens,
      temperature, reasoning, maxRetries: 0, timeoutMs, cacheRetention: 'none',
      // Keep the configured cap even on compatible gateways with smaller limits.
      onPayload(payload) {
        if (stream === responses) payload.max_output_tokens = maxTokens;
      },
    }),
    finishTurn: () => ({ action: 'end' }),
  });
  let bytes = 0;
  agent.subscribe(event => {
    if (event.type !== 'message_update') return;
    const delta = event.assistantMessageEvent;
    if (delta.type === 'text_delta' && delta.delta) {
      bytes += Buffer.byteLength(delta.delta);
      if (bytes <= maxText) process.stdout.write(JSON.stringify({ delta: delta.delta }) + '\n');
    }
    if (bytes > maxText || delta.type === 'toolcall_start') agent.abort();
  });
  // Keep new messages and replayed text in the same plain-string wire format.
  await agent.prompt({ role: 'user', content: text, timestamp: Date.now() });
  if (streaming) {
    const last = agent.state.messages.at(-1);
    if (last?.role !== 'assistant' || last.stopReason !== 'stop' ||
        (stream === responses && last.rawStopReason !== 'completed') ||
        (stream === completions && last.rawStopReason !== 'stop') ||
        last.content.some(part => part.type === 'toolCall')) throw new Error();
    reply = last.content.filter(part => part.type === 'text').map(part => part.text).join('');
  }
  if (typeof reply !== 'string' || !reply.trim() || Buffer.byteLength(reply) > maxText ||
      (apiKey && reply.includes(apiKey))) throw new Error();
  if (!streaming) process.stdout.write(JSON.stringify({ delta: reply }) + '\n');
  return reply;
}

async function main() {
  const chunks = [];
  let size = 0;
  for await (const chunk of process.stdin) {
    size += chunk.length;
    if (size > 16 << 20) throw new Error();
    chunks.push(chunk);
  }
  const request = JSON.parse(Buffer.concat(chunks).toString('utf8'));
  const text = await chat(request);
  process.stdout.write(JSON.stringify({ text }) + '\n');
}

// Provider failures may contain request headers, response bodies or prompts.
main().catch(() => { process.exitCode = 1; });
