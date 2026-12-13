"use strict";

// Time, swappable in tests.
module.exports = {
  now: () => Date.now(),
  sleep: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
};
