import { describe, expect, it } from 'vitest';

import { SseParser } from './sse';

describe('SseParser', () => {
  it('parses the frames kaddie-sessions sends', () => {
    const p = new SseParser();
    const frames = p.feed('event: summary\ndata: {"id":"s"}\n\nid: 3\nevent: record\ndata: {"seq":3}\n\n: keepalive\n\nevent: end\ndata: {"reason":"SlowConsumer"}\n\n');
    expect(frames).toEqual([
      { event: 'summary', data: '{"id":"s"}' },
      { id: '3', event: 'record', data: '{"seq":3}' },
      { event: 'end', data: '{"reason":"SlowConsumer"}' },
    ]);
  });

  it('handles frames split across chunks, CRLF and multi-line data', () => {
    const p = new SseParser();
    expect(p.feed('id: 7\r\nevent: rec')).toEqual([]);
    expect(p.feed('ord\r\ndata: a\r\ndata: b\r\n')).toEqual([]);
    expect(p.feed('\r\n')).toEqual([{ id: '7', event: 'record', data: 'a\nb' }]);
  });

  it('drops comments and ignores a blank line with nothing before it', () => {
    const p = new SseParser();
    expect(p.feed(': keepalive\n\n\n')).toEqual([]);
  });
});
