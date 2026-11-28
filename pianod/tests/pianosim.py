"""A piano to test against: it answers a note the way the log of 110,000 observed notes says the
real one does (docs/design.md, "What the observed notes showed"), with numbers a test can set.

  - a note strikes later than the calibration says: more so the softer it is sent, under the
    pedal, with more keys already down, and by an amount of its own for each key;
  - let go before it strikes, it never sounds;
  - sent too softly for its key, it never sounds however long it is held.
No randomness: a test that fails fails the same way twice.
"""

from pianod.calibration import Calibration


class Piano:
    def __init__(self, cal: Calibration | None = None, key_late=None, floors=None):
        self.cal = cal or Calibration()
        self.key_late = key_late or {}        # key -> seconds late, its own
        self.floors = floors or {}            # key -> the softest sent velocity that sounds

    def strike(self, key: int, ov: int, pedal: bool = False, down: int = 0) -> float:
        """Seconds from the note being sent to the hammer landing."""
        late = 0.020 if ov < 30 else 0.012 if ov < 45 else 0.008 if ov < 75 else 0.004
        if pedal:
            late *= 2
        late += 0.0012 * max(0, min(down, 8) - 1)
        return self.cal.base_l_on(key, ov, pedal) + late + self.key_late.get(key, 0.0)

    def play(self, key: int, ov: int, held: float, pedal: bool = False, down: int = 0):
        """What the sensors report: (seconds to the strike, or None if it never sounded)."""
        if ov < self.floors.get(key, 12):
            return None
        t = self.strike(key, ov, pedal, down)
        return t if held >= t - 0.005 else None
