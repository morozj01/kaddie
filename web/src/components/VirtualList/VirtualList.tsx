import {
  forwardRef,
  useCallback,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type Ref,
} from 'react';

export interface VirtualListHandle {
  scrollToIndex(index: number): void;
  scrollToEnd(): void;
  isAtEnd(): boolean;
}

export interface VirtualListProps<T> {
  items: readonly T[];
  itemKey: (item: T, index: number) => string;
  render: (item: T, index: number) => ReactNode;
  ariaLabel: string;
  className?: string;
  estimateHeight?: number;
  overscan?: number;
  windowAbove?: number;
  onScroll?: () => void;
}

const FALLBACK_VIEWPORT = 800;

function VirtualListInner<T>(
  {
    items,
    itemKey,
    render,
    ariaLabel,
    className,
    estimateHeight = 96,
    overscan = 6,
    windowAbove = 150,
    onScroll,
  }: VirtualListProps<T>,
  ref: Ref<VirtualListHandle>,
) {
  const box = useRef<HTMLDivElement>(null);
  const [heights, setHeights] = useState<ReadonlyMap<string, number>>(() => new Map());
  const [scrollTop, setScrollTop] = useState(0);
  const [viewport, setViewport] = useState(FALLBACK_VIEWPORT);
  const windowed = items.length > windowAbove;

  const keys = useMemo(() => items.map(itemKey), [items, itemKey]);
  const offsets = useMemo(() => {
    const out = new Array<number>(items.length + 1);
    let y = 0;
    for (let i = 0; i < items.length; i++) {
      out[i] = y;
      y += heights.get(keys[i] ?? '') ?? estimateHeight;
    }
    out[items.length] = y;
    return out;
  }, [items.length, keys, estimateHeight, heights]);
  const total = offsets[items.length] ?? 0;

  let first = 0;
  let last = items.length - 1;
  if (windowed) {
    let lo = 0;
    let hi = items.length - 1;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if ((offsets[mid + 1] ?? 0) <= scrollTop) lo = mid + 1;
      else hi = mid;
    }
    first = Math.max(0, lo - overscan);
    let end = lo;
    while (end < items.length - 1 && (offsets[end + 1] ?? 0) < scrollTop + viewport) end++;
    last = Math.min(items.length - 1, end + overscan);
  }

  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const read = () => setViewport(el.clientHeight || FALLBACK_VIEWPORT);
    read();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(read);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  useLayoutEffect(() => {
    const el = box.current;
    if (!el || !windowed) return;
    const changed = new Map<string, number>();
    for (const child of el.querySelectorAll<HTMLElement>('[data-vkey]')) {
      const h = child.offsetHeight;
      const k = child.dataset.vkey ?? '';
      if (h > 0 && Math.abs((heights.get(k) ?? estimateHeight) - h) >= 1) changed.set(k, h);
    }
    if (changed.size > 0) setHeights((prev) => new Map([...prev, ...changed]));
  }, [windowed, estimateHeight, heights, first, last, items, render]);

  const scrollToIndex = useCallback(
    (index: number) => {
      const el = box.current;
      if (!el) return;
      if (windowed) {
        const y = offsets[Math.max(0, Math.min(index, items.length - 1))] ?? 0;
        el.scrollTop = y;
        setScrollTop(y);
      } else {
        const row = el.querySelector<HTMLElement>(`[data-index="${index}"]`);
        if (row) {
          if (typeof row.scrollIntoView === 'function') row.scrollIntoView({ block: 'start' });
          else el.scrollTop = row.offsetTop;
        }
      }
    },
    [windowed, offsets, items.length],
  );

  useImperativeHandle(
    ref,
    () => ({
      scrollToIndex,
      scrollToEnd: () => {
        const el = box.current;
        if (!el) return;
        el.scrollTop = el.scrollHeight;
        setScrollTop(el.scrollTop);
      },
      isAtEnd: () => {
        const el = box.current;
        return !el || el.scrollHeight - el.scrollTop - el.clientHeight < 96;
      },
    }),
    [scrollToIndex],
  );

  const cls = ['virtual-list', className].filter(Boolean).join(' ');
  const handleScroll = () => {
    if (windowed && box.current) setScrollTop(box.current.scrollTop);
    onScroll?.();
  };

  if (!windowed) {
    return (
      <div ref={box} className={cls} role="feed" aria-label={ariaLabel} tabIndex={0} onScroll={handleScroll}>
        {items.map((item, i) => (
          <div key={keys[i]} data-index={i} className="virtual-row">
            {render(item, i)}
          </div>
        ))}
      </div>
    );
  }
  const drawn: ReactNode[] = [];
  for (let i = first; i <= last; i++) {
    const item = items[i];
    if (item === undefined) continue;
    drawn.push(
      <div
        key={keys[i]}
        data-index={i}
        data-vkey={keys[i]}
        className="virtual-row virtual-row-abs"
        style={{ top: offsets[i] ?? 0 }}
      >
        {render(item, i)}
      </div>,
    );
  }
  return (
    <div ref={box} className={cls} role="feed" aria-label={ariaLabel} tabIndex={0} onScroll={handleScroll}>
      <div className="virtual-space" style={{ height: total }}>
        {drawn}
      </div>
    </div>
  );
}

export const VirtualList = forwardRef(VirtualListInner) as <T>(
  props: VirtualListProps<T> & { ref?: Ref<VirtualListHandle> },
) => ReactNode;
