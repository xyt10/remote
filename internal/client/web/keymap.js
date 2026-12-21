// KeyboardEvent.code -> Linux evdev key code (the wire format's key ids).
export const KEYMAP = (() => {
  const m = {
    Escape: 1, Minus: 12, Equal: 13, Backspace: 14, Tab: 15, BracketLeft: 26, BracketRight: 27,
    Enter: 28, ControlLeft: 29, Semicolon: 39, Quote: 40, Backquote: 41, ShiftLeft: 42, Backslash: 43,
    Comma: 51, Period: 52, Slash: 53, ShiftRight: 54, NumpadMultiply: 55, AltLeft: 56, Space: 57,
    CapsLock: 58, NumLock: 69, ScrollLock: 70, Numpad7: 71, Numpad8: 72, Numpad9: 73, NumpadSubtract: 74,
    Numpad4: 75, Numpad5: 76, Numpad6: 77, NumpadAdd: 78, Numpad1: 79, Numpad2: 80, Numpad3: 81,
    Numpad0: 82, NumpadDecimal: 83, IntlBackslash: 86, F11: 87, F12: 88, IntlRo: 89, Convert: 92,
    KanaMode: 93, NonConvert: 94, NumpadEnter: 96, ControlRight: 97, NumpadDivide: 98, PrintScreen: 99,
    AltRight: 100, Home: 102, ArrowUp: 103, PageUp: 104, ArrowLeft: 105, ArrowRight: 106, End: 107,
    ArrowDown: 108, PageDown: 109, Insert: 110, Delete: 111, AudioVolumeMute: 113, AudioVolumeDown: 114,
    AudioVolumeUp: 115, NumpadEqual: 117, Pause: 119, NumpadComma: 121, Lang1: 122, Lang2: 123,
    IntlYen: 124, MetaLeft: 125, MetaRight: 126, ContextMenu: 127, MediaTrackNext: 163,
    MediaPlayPause: 164, MediaTrackPrevious: 165, MediaStop: 166,
  };
  '1234567890'.split('').forEach((d, i) => (m['Digit' + d] = 2 + i));
  'QWERTYUIOP'.split('').forEach((c, i) => (m['Key' + c] = 16 + i));
  'ASDFGHJKL'.split('').forEach((c, i) => (m['Key' + c] = 30 + i));
  'ZXCVBNM'.split('').forEach((c, i) => (m['Key' + c] = 44 + i));
  for (let i = 1; i <= 10; i++) m['F' + i] = 58 + i;
  for (let i = 13; i <= 24; i++) m['F' + i] = 170 + i;
  return m;
})();
