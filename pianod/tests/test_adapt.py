"""The model that corrects itself: every note the piano plays is measured against what the model
expected, and the model moves (adapt.py). Tested against a simulated piano (pianosim.py)."""
import json

import pytest

from pianod import adapt
from pianod.calibration import Calibration
from pianod.smf import Event
from pianosim import Piano


def learn_from(piano, cal, ad, notes):
    """Play notes [(key, ov, pedal, down)] held long, and teach the model what came back."""
    for key, ov, pedal, down in notes:
        got = piano.play(key, ov, held=1.0, pedal=pedal, down=down)
        ad.learn(key, ov, pedal, down, None if got is None else got * 1000, None, cal.base_l_on(key, ov, pedal) * 1000)


def error_ms(piano, cal, key, ov, pedal=False, down=0):
    return (piano.strike(key, ov, pedal, down) - cal.l_on(key, ov, pedal, down)) * 1000


@pytest.fixture
def cal():
    c = Calibration()
    c.adapt = adapt.Adapt()
    return c


def test_with_nothing_learnt_the_model_is_the_calibration(cal):
    assert cal.l_on(60, 50) == cal.base_l_on(60, 50)
    assert cal.velocity(60, 20.0) == Calibration().velocity(60, 20.0)


def test_timing_is_learnt_by_velocity_pedal_notes_down_and_key(cal):
    piano = Piano(key_late={72: 0.009})
    before = [abs(error_ms(piano, cal, k, ov, p, d)) for k in (48, 60, 72) for ov in (20, 40, 60, 90) for p in (False, True) for d in (0, 6)]
    music = [(k, ov, p, d) for _ in range(40) for k in (48, 60, 72) for ov in (18, 25, 38, 50, 62, 80, 95) for p in (False, True) for d in (0, 2, 4, 6, 8)]
    learn_from(piano, cal, cal.adapt, music)
    after = [abs(error_ms(piano, cal, k, ov, p, d)) for k in (48, 60, 72) for ov in (20, 40, 60, 90) for p in (False, True) for d in (0, 6)]
    assert max(before) > 30 and sum(before) / len(before) > 12          # soft, pedalled, crowded notes landed late
    assert sum(after) / len(after) < 2.5 and max(after) < 7
    assert error_ms(piano, cal, 72, 60) == pytest.approx(0, abs=3)      # the key with a lateness of its own
    assert cal.l_on(72, 60) - cal.l_on(60, 60) == pytest.approx(0.009, abs=0.003)


def test_one_odd_note_does_not_move_the_model(cal):
    for _ in range(50):
        cal.adapt.learn(60, 50, False, 0, cal.base_l_on(60, 50) * 1000 + 8, None, cal.base_l_on(60, 50) * 1000)
    settled = cal.l_on(60, 50)
    cal.adapt.learn(60, 50, False, 0, cal.base_l_on(60, 50) * 1000 + 180, None, cal.base_l_on(60, 50) * 1000)   # a glitch
    assert abs(cal.l_on(60, 50) - settled) < 0.002
    # and however wrong the piano, a correction stays within its bounds
    for _ in range(500):
        cal.adapt.learn(61, 50, False, 0, 900.0, None, cal.base_l_on(61, 50) * 1000)
    assert cal.l_on(61, 50) - cal.base_l_on(61, 50) <= adapt.MAX_LATE / 1000 + 1e-9


def test_a_key_that_did_not_sound_is_asked_for_more_at_once_and_eases_back_slowly(cal):
    piano = Piano(floors={60: 27})
    soft = cal.velocity(60, 20.0)
    assert soft < 27 and piano.play(60, soft, held=1.0) is None         # too soft for this key: silence
    learn_from(piano, cal, cal.adapt, [(60, soft, False, 0)])
    again = cal.velocity(60, 20.0)                                      # the very next one is sent harder
    assert again > soft
    for _ in range(6):                                                  # and harder still until it sounds
        if piano.play(60, cal.velocity(60, 20.0), held=1.0) is not None:
            break
        learn_from(piano, cal, cal.adapt, [(60, cal.velocity(60, 20.0), False, 0)])
    assert piano.play(60, cal.velocity(60, 20.0), held=1.0) is not None
    assert cal.velocity(62, 20.0) == soft                               # its neighbour is as it was
    raised = cal.velocity(60, 20.0)
    learn_from(piano, cal, cal.adapt, [(60, raised, False, 0)] * 30)    # a few that sound prove nothing yet
    assert cal.velocity(60, 20.0) == raised
    learn_from(piano, cal, cal.adapt, [(60, raised, False, 0)] * (adapt.EASE_AFTER * 3))
    assert soft < cal.velocity(60, 20.0) < raised                       # then it eases back, a step at a time
    assert cal.velocity(60, 20.0) <= cal.velocity(60, 1.0) + adapt.MAX_FLOOR


def test_a_note_let_go_before_it_struck_teaches_nothing_about_the_floor(cal):
    soft = cal.velocity(60, 20.0)
    cal.adapt.learn(60, soft, False, 0, None, 60.0, cal.base_l_on(60, soft) * 1000)     # released after 60 ms: never landed
    assert cal.velocity(60, 20.0) == soft


def test_a_note_is_not_let_go_before_the_model_says_it_has_struck(cal):
    """85% of the notes that never sounded had been released before the hammer landed."""
    piano = Piano()
    learn_from(piano, cal, cal.adapt, [(k, ov, p, d) for _ in range(40) for k in (60,) for ov in (18, 25, 38, 50) for p in (False, True) for d in (0, 3)])
    grace = [Event("cc", 0.0, 64, 127), Event("on", 1.0, 60, 30), Event("off", 1.03, 60, 0)]           # a 30 ms grace note, soft, pedalled
    plain = Calibration()
    def sounds(c):
        sent = c.render(grace, lambda v: 40.0)
        on = next(s for s in sent if s.kind == "on")
        off = next(s for s in sent if s.kind == "off")
        return piano.play(60, on.b, held=off.time - on.time, pedal=True) is not None
    assert not sounds(plain) and sounds(cal)


def test_what_is_learnt_is_kept_and_a_new_calibration_starts_it_afresh(tmp_path, cal):
    piano = Piano(key_late={60: 0.010}, floors={60: 27})
    learn_from(piano, cal, cal.adapt, [(60, 50, False, 0)] * 80 + [(60, 14, False, 0)])
    path = str(tmp_path / "adapt.json")
    cal.adapt.save(path, anchor="cal-1")
    back = adapt.load(path, anchor="cal-1")
    assert back.late(60, 50, False, 0) == pytest.approx(cal.adapt.late(60, 50, False, 0)) and back.floor(60, False) == cal.adapt.floor(60, False)
    assert json.load(open(path))["anchor"] == "cal-1"
    fresh = adapt.load(path, anchor="cal-2")                            # the piano was calibrated again since
    assert fresh.late(60, 50, False, 0) == 0 and fresh.floor(60, False) == 0
    assert adapt.load(str(tmp_path / "nothing.json"), anchor="x").late(60, 50, False, 0) == 0


def test_the_model_says_when_it_has_moved_enough_to_matter(cal):
    assert not cal.adapt.moved()
    cal.adapt.learn(60, 14, False, 0, None, None, 140.0)               # a held note that never sounded: at once
    assert cal.adapt.moved() and not cal.adapt.moved()                  # said once
    for _ in range(3):
        cal.adapt.learn(60, 50, False, 0, 82.0, None, 80.0)             # 2 ms off: not worth re-timing the piece
    assert not cal.adapt.moved()
