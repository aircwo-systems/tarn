import day from "./art/tarn-day.webp";
import night from "./art/tarn-night.webp";
import buoyDayLit from "./art/buoy-day-lit.webp";
import buoyDayResting from "./art/buoy-day-resting.webp";
import buoyDayTrouble from "./art/buoy-day-trouble.webp";
import buoyNightLit from "./art/buoy-night-lit.webp";
import buoyNightResting from "./art/buoy-night-resting.webp";
import buoyNightTrouble from "./art/buoy-night-trouble.webp";

export type TarnLight = "day" | "night";
export type BuoyState = "lit" | "resting" | "trouble";

export const PIC = { w: 1672, h: 941, lampX: 0.1794, lampY: 0.4787, lampW: 0.0084, lampH: 0.018, waterline: 0.556 };
export const TARN_ART: Record<TarnLight, string> = { day, night };
export const TARN_MUTE: Record<TarnLight, number> = { day: 0.05, night: 0.15 };
export const BUOY: Record<TarnLight, Record<BuoyState, string>> = {
  day: { lit: buoyDayLit, resting: buoyDayResting, trouble: buoyDayTrouble },
  night: { lit: buoyNightLit, resting: buoyNightResting, trouble: buoyNightTrouble },
};
export const BUOY_PIC = { w: 108, h: 150, waterline: 0.9 };
