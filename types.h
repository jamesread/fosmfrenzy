// Types shared by the sketch: game events and the outgoing protocol Line.
//
// Kept in a header because the Arduino builder generates prototypes for
// .ino functions at the top of the sketch, before any class defined there.
#pragma once
#include <Arduino.h>

enum EventType : byte { EV_HIT, EV_MISS, EV_TIMEOUT };

struct GameEvent {
  unsigned long seq;
  unsigned long timeMs;     // since game start
  unsigned int reactionMs;  // hit: reaction time; miss: ms since a light last switched
  byte type;
  byte button;
};

// One outgoing protocol line, sealed with an XOR checksum.
const byte LINE_MAX = 120;

class Line : public Print {
 public:
  Line() : len(0), overflow(false) {}
  size_t write(uint8_t b) override {
    if (len >= LINE_MAX - 4) {
      overflow = true;
      return 0;
    }
    buf[len++] = b;
    return 1;
  }
  void seal() {
    byte x = 0;
    for (byte i = 0; i < len; ++i) x ^= buf[i];
    static const char HEX_DIGITS[] = "0123456789ABCDEF";
    buf[len++] = '*';
    buf[len++] = HEX_DIGITS[x >> 4];
    buf[len++] = HEX_DIGITS[x & 0x0F];
    buf[len++] = '\n';
  }
  char buf[LINE_MAX];
  byte len;
  bool overflow;
};
