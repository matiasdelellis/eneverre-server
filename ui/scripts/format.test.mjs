import { test } from "node:test";
import assert from "node:assert/strict";
import {
  blankToNull,
  displayName,
  formatBitrate,
  formatBytes,
  formatUptime,
  pad2,
} from "../js/util/format.js";

test("blankToNull trims strings and maps empty to null", () => {
  assert.equal(blankToNull("  hello  "), "hello");
  assert.equal(blankToNull("   "), null);
  assert.equal(blankToNull(null), null);
  assert.equal(blankToNull(undefined), null);
});

test("displayName joins non-empty names", () => {
  assert.equal(displayName({ first_name: "Ada", last_name: "Lovelace" }), "Ada Lovelace");
  assert.equal(displayName({ first_name: "Ada", last_name: null }), "Ada");
  assert.equal(displayName({}), "");
  assert.equal(displayName(null), "");
});

test("pad2 zero-pads single digits", () => {
  assert.equal(pad2(0), "00");
  assert.equal(pad2(9), "09");
  assert.equal(pad2(12), "12");
});

test("formatBytes uses base-1024 units and guards invalid values", () => {
  assert.equal(formatBytes(0), "0 B");
  assert.equal(formatBytes(1024), "1.0 KiB");
  assert.equal(formatBytes(1536), "1.5 KiB");
  assert.equal(formatBytes(1024 ** 3), "1.0 GiB");
  assert.equal(formatBytes(-1), "—");
  assert.equal(formatBytes(NaN), "—");
  assert.equal(formatBytes("1024"), "—");
});

test("formatBitrate uses decimal units and guards invalid values", () => {
  assert.equal(formatBitrate(6_500_000), "6.5 Mbit/s");
  assert.equal(formatBitrate(480_400), "480 kbit/s");
  assert.equal(formatBitrate(0), "—");
  assert.equal(formatBitrate(undefined), "—");
});

test("formatUptime renders compact day/hour/minute/second spans", () => {
  assert.equal(formatUptime(45), "45s");
  assert.equal(formatUptime(125), "2m");
  assert.equal(formatUptime(3 * 3600 + 12 * 60), "3h 12m");
  assert.equal(formatUptime(2 * 86400 + 5 * 3600), "2d 5h");
  assert.equal(formatUptime(-5), "—");
  assert.equal(formatUptime(Infinity), "—");
});
