// Shapes of what the server sends, for `tsc --checkJs`. A .d.ts, so web/embed.go never serves it.
import type { Outcome } from "./util.js";

export type Bounds = [[west: number, south: number], [east: number, north: number]];
export type Drilldown = { label: string; url?: string; text?: string; apis?: string[] };

/** /config.json: the public slice of the server's config. */
export type Config = {
  apis: { name: string; label?: string; host?: string }[];
  /** the point every arc lands on */
  origin: { lat: number; lon: number; label?: string };
  views?: { name: string; bounds: Bounds }[];
  drilldowns?: Drilldown[];
  /** product name for white-labeled installs, default "Specter" */
  title?: string;
  /** extra links in the panel; urls may use {from} and {to} */
  links?: { label: string; url: string }[];
};

/** One sampled request on the websocket. */
export type LiveEvent = { lat: number; lon: number; api: string; outcome: Outcome; colo: string; asn: number /** request start, unix ms */; t?: number };
export type Totals = Record<Outcome, number>;

/** A websocket frame: a batch, or a bare heartbeat ({"hb":1}). */
export type Batch = {
  /** unix ms the server received it; replays keep it */
  at?: number;
  /** a sample that keeps errors first */
  events?: LiveEvent[];
  /** the whole batch, before sampling */
  totals?: Partial<Totals>;
  /** from Instant Logs rather than Logpush */
  live?: boolean;
};

export type Counts = { total: number; errors: number };
export type HotRoute = Counts & { api: string; lat: number; lon: number; colo: string; asn: number; name?: string; top_statuses?: [string, number][] };
export type PathRow = Counts & { path: string; statuses?: Record<string, number> };

/** /api/summary: every request (not sampled) over the last few minutes, optionally filtered. */
export type Summary = Counts & {
  as_of: number;
  /** the server's clock when it answered; as_of stops when ingest does */
  now?: number;
  /** process start; earlier minutes are incomplete */
  since?: number;
  window_minutes?: number;
  by_outcome?: Partial<Totals>;
  statuses?: Record<string, number>;
  per_minute?: (Counts & { t: number; by_api?: Record<string, Partial<Totals>> })[];
  apis?: (Counts & { api: string })[];
  colos?: (Counts & { colo: string })[];
  asns?: (Counts & { asn: number; name?: string })[];
  cities?: (Counts & { lat: number; lon: number })[];
  hot_routes?: HotRoute[];
  /** only when filtered */
  paths?: PathRow[];
};

/** What the card is about; any subset, as /api/summary filters by it. */
export type Selection = { api?: string; lat?: number; lon?: number; colo?: string; asn?: number };
