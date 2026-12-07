// Types for the vendored MapLibre build, limited to what Specter calls. Not served: embed.go skips .ts.
type LngLat = [number, number];
// biome-ignore lint/suspicious/noShadowRestrictedNames: MapLibre names its class Map
export class Map {
  constructor(options: object);
  on(type: "error", listener: (ev: { error: Error; sourceId?: string }) => void): this;
  on(type: string, listener: (ev: { point: { x: number; y: number } }) => void): this;
  project(lngLat: LngLat): { x: number; y: number };
  fitBounds(bounds: [LngLat, LngLat], options?: object): this;
  getCanvas(): HTMLCanvasElement;
}
export function setWorkerUrl(url: string): void;
