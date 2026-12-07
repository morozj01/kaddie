import { cleanup } from '@testing-library/react';
import { afterEach, beforeEach, vi } from 'vitest';

const inBrowser = typeof window !== 'undefined';

beforeEach(() => {
  if (!inBrowser) return;
  window.sessionStorage.clear();
  window.localStorage.clear();
  if (!navigator.clipboard) {
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockResolvedValue(undefined) }, configurable: true });
  }
  vi.mocked(navigator.clipboard.writeText).mockClear();
  if (!Element.prototype.scrollIntoView) Element.prototype.scrollIntoView = () => undefined;
});

afterEach(() => {
  if (inBrowser) cleanup();
  vi.useRealTimers();
});
