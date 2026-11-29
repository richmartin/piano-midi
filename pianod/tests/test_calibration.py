import pytest
import json
import time

from pianod import calibration
from pianod.calibration import DEFAULTS, LEAD, MIN_VELOCITY, TOP_VELOCITY, Calibration, file_loudness
from pianod.looper import Looper
from pianod.midiio import CollectOut
from pianod.player import Player
from pianod.smf import Event

AS_IS = lambda v: v                                          # noqa: E731


def notes(*specs):
    """(key, on, off, velocity) -> sound-time events."""
    ev = []
    for key, on, off, vel in specs:
        ev += [Event("on", on, key, vel), Event("off", off, key)]
    return sorted(ev, key=lambda e: e.time)


def sent_for(rendered, key, kind):
    return [s for s in rendered if s.a == key and s.kind == kind]


class TestVelocity:
    def test_the_middle_c_curve_inverts(self):
        cal = Calibration()
        assert cal.velocity(60, 33) == 15                    # the measured floor
        assert abs(cal.velocity(60, 64) - 60) <= 1
        assert abs(cal.velocity(60, 91) - 100) <= 1

    def test_clamped_to_what_sounds(self):
        cal = Calibration()
        assert cal.velocity(60, 1) == calibration.MIN_VELOCITY
        assert cal.velocity(60, 500) == 127

    def test_per_key_parameters_override_defaults(self):
        cal = Calibration({"60": {"sv": 1.0, "mv": 10}})
        assert cal.velocity(60, 50) == 60
        assert cal.velocity(61, 50) == Calibration().velocity(61, 50)


class TestRender:
    def test_soft_notes_go_earlier_than_loud(self):
        cal = Calibration()
        r = cal.render(notes((60, 1.0, 2.0, 33), (64, 1.0, 2.0, 91)), AS_IS)
        soft, loud = sent_for(r, 60, "on")[0], sent_for(r, 64, "on")[0]
        assert soft.time < loud.time < 1.0
        assert abs(1.0 - soft.time - 0.145) < 0.001          # l_on at velocity 15
        assert soft.sound == loud.sound == 1.0

    def test_note_offs_go_early_by_the_damper_latency(self):
        r = Calibration().render(notes((60, 0.0, 2.0, 80)), AS_IS)
        assert abs(sent_for(r, 60, "off")[0].time - (2.0 - DEFAULTS["l_off"])) < 1e-9

    def test_a_grace_note_is_held_long_enough_to_sound(self):
        cal = Calibration()
        r = cal.render(notes((60, 1.0, 1.03, 33)), AS_IS)    # 30 ms, at the floor
        on, off = sent_for(r, 60, "on")[0], sent_for(r, 60, "off")[0]
        assert off.time - on.time >= cal.md(60, 15) - 1e-9

    def test_a_restrike_shortens_the_note_before_it(self):
        cal = Calibration()
        r = cal.render(notes((60, 1.0, 1.5, 64), (60, 1.52, 2.0, 64)), AS_IS)
        (on1, on2), (off1, _) = sent_for(r, 60, "on"), sent_for(r, 60, "off")
        assert off1.time <= on2.time - cal.mr(60) + 1e-9
        assert on1.time < off1.time < on2.time

    def test_a_note_the_key_has_no_time_for_is_not_sent_and_the_next_is_on_time(self):
        """A soft note 20 ms before a loud one on the same key cannot strike before the key is
        wanted again: sent anyway it is silent and spoils the loud one too."""
        cal = Calibration()
        r = cal.render(notes((60, 1.0, 1.01, 33), (60, 1.02, 1.5, 120)), AS_IS)
        mine = [s for s in r if s.a == 60]
        assert [s.kind for s in mine] == ["on", "off"]
        assert mine[0].sound == 1.02 and mine[0].time == pytest.approx(1.02 - cal.l_on(60, mine[0].b))

    def test_a_quick_ornament_on_one_key_speaks_the_repeat_waiting_for_the_key(self):
        """Zeus's inverted mordent in "Gute Nacht": E 70 ms, F 70 ms, E again, softly. Measured on the
        piano, the first E was let go after 62 ms (before it struck) to make room for the second,
        and neither sounded. Now the first is held until it strikes and the second waits for the key."""
        cal = Calibration()
        ev = notes((64, 11.809, 11.879, 45), (65, 11.879, 11.949, 45), (64, 11.949, 12.093, 45))
        r = cal.render(ev, lambda v: 58.0)
        e = [s for s in r if s.a == 64]
        assert [s.kind for s in e] == ["on", "off", "on", "off"]
        on1, off1, on2, off2 = e
        strike1 = on1.time + cal.l_on(64, on1.b)
        assert strike1 == pytest.approx(11.809) and off1.time >= strike1 - 1e-9          # held until it has struck
        assert on2.time - off1.time >= cal.mr(64) - 1e-9                                  # the key is back before it goes again
        lands = on2.time + cal.l_on(64, on2.b)
        assert 0 <= lands - 11.949 <= 0.060 + 1e-9                                        # a little late, no more
        assert off2.time >= lands - 1e-9
        f = [s for s in r if s.a == 65]
        assert [s.kind for s in f] == ["on", "off"] and f[1].time >= f[0].time + cal.l_on(65, f[0].b) - 1e-9

    def test_overlapping_notes_on_one_key_end_at_the_restrike(self):
        ev = [Event("on", 0.0, 60, 64), Event("on", 1.0, 60, 64),
              Event("off", 1.5, 60), Event("off", 2.0, 60)]
        r = Calibration().render(ev, AS_IS)
        assert [s.kind for s in r if s.a == 60] == ["on", "off", "on", "off"]

    def test_pedals_go_early_too(self):
        r = Calibration().render([Event("cc", 1.0, 64, 127)], AS_IS)
        assert r[0].kind == "cc" and r[0].time < 1.0 and r[0].sound == 1.0

    def test_silent_notes_are_dropped_with_their_offs(self):
        r = Calibration().render(notes((60, 0.0, 1.0, 50)), lambda v: 0)
        assert r == []

    def test_send_order_puts_offs_before_ons_at_the_same_instant(self):
        r = Calibration().render(notes((60, 0.0, 1.0, 64), (62, 0.0, 1.0, 64)), AS_IS)
        times = [s.time for s in r]
        assert times == sorted(times)

    def test_nothing_is_sent_more_than_lead_early(self):
        cal = Calibration({"60": {"l_on": [[0, 5.0]]}})
        r = cal.render(notes((60, 1.0, 2.0, 64)), AS_IS)
        assert sent_for(r, 60, "on")[0].time >= 1.0 - LEAD - 1e-9


class TestPedal:
    KEY = {"60": {"sv_p": 1.0, "mv_p": 5.0, "v_min_p": 30}}

    def test_a_note_under_the_pedal_uses_the_pedal_curve(self):
        cal = Calibration(self.KEY)
        ev = sorted(notes((60, 1, 1.5, 40), (60, 3, 3.5, 40))
                    + [Event("cc", 2, 64, 127), Event("cc", 4, 64, 0)], key=lambda e: e.time)
        on = [s.b for s in cal.render(ev, AS_IS) if s.kind == "on"]
        assert on == [cal.velocity(60, 40), max(cal.velocity(60, 40), 30, round(40 * 1.0 + 5))]
        assert on[1] > on[0]

    def test_whichever_asks_for_more(self):
        cal = Calibration(self.KEY)
        assert cal.velocity(60, 100, pedal=True) == cal.velocity(60, 100)
        assert cal.velocity(60, 1, pedal=True) == 30                     # its own floor

    def test_the_pedal_goes_early_by_its_own_measured_times(self):
        cal = Calibration({"60": {"l_on_p": [[0, 0.2]]}}, l_cc_down=0.09, l_cc_up=0.12)
        ev = sorted(notes((60, 1, 1.5, 64), (60, 3, 3.5, 64))
                    + [Event("cc", 2, 64, 127), Event("cc", 4, 64, 0), Event("cc", 4, 67, 127)],
                    key=lambda e: e.time)
        r = cal.render(ev, AS_IS)
        cc = {(s.a, s.b): s.time for s in r if s.kind == "cc"}
        assert abs(cc[(64, 127)] - 1.91) < 1e-9 and abs(cc[(64, 0)] - 3.88) < 1e-9
        assert abs(cc[(67, 127)] - (4 - calibration.L_CC)) < 1e-9
        ons = [s.time for s in r if s.kind == "on"]
        assert abs(ons[0] - (1 - cal.l_on(60, 60))) < 1e-9 and abs(ons[1] - 2.8) < 1e-9

    def test_no_pedal_curve_no_change(self):
        cal = Calibration()
        assert cal.velocity(60, 40, pedal=True) == cal.velocity(60, 40)


class TestStandardVelocity:
    """A velocity means what MIDI says it means (1 the softest, 127 the loudest); the volume is a
    factor on it; and only then is it this piano's business: onto the range its keys can play."""

    def test_the_whole_scale_lands_on_what_the_piano_can_play(self):
        cal = Calibration()
        floor, top = cal.playable()
        loud = cal.standard(8)                               # volume 8: as written
        assert loud(1) == pytest.approx(floor, abs=0.5) and loud(127) == pytest.approx(top)
        assert loud(64) == pytest.approx(floor + (top - floor) * 64 / 127)
        # the softest velocity still sounds, the loudest asks for no more than the piano has
        assert cal.velocity(60, loud(1)) >= MIN_VELOCITY and cal.velocity(60, loud(127)) <= TOP_VELOCITY

    def test_a_quiet_piece_stays_quiet(self):
        """Zeus's "Gute Nacht" opens at 40-62 (marked p). It was once re-centred and stretched to
        the piano's ceiling; now it sits in the lower half of what the piano can play."""
        cal = Calibration()
        floor, top = cal.playable()
        loud = cal.standard(8)
        assert loud(49) < floor + (top - floor) * 0.4 and loud(62) < floor + (top - floor) * 0.5
        assert loud(40) < loud(49) < loud(62)                # and its own shape is kept, not stretched
        assert loud(62) - loud(40) == pytest.approx((top - floor) * 22 / 127)

    def test_volume_is_a_factor_on_the_velocity_before_the_piano(self):
        cal = Calibration()
        floor, top = cal.playable()
        assert cal.standard(1)(100) == 0                     # volume 1 is silence
        assert cal.standard(4)(100) < cal.standard(8)(100) < cal.standard(11)(100)
        assert cal.standard(4)(100) == pytest.approx(cal.standard(8)(100 * 3 / 7))   # the same as a softer note
        assert cal.standard(11)(127) == pytest.approx(top)   # louder than the scale's top is the top
        assert cal.standard(2)(1) >= floor                   # however soft, it is asked to sound

    def test_the_playable_range_comes_from_the_keys_calibration(self):
        soft = {"sv": 1.5, "mv": -40.0}                     # needs more to sound, and has less at the top
        even = Calibration({k: dict(soft) for k in range(21, 109)})
        floor, top = even.playable()
        assert floor == pytest.approx((MIN_VELOCITY + 40) / 1.5) and top == pytest.approx((TOP_VELOCITY + 40) / 1.5)
        # one odd key doesn't move the range every other key plays in
        odd = Calibration({**{k: dict(soft) for k in range(21, 109)}, 60: {"sv": 3.0, "mv": -150.0}})
        assert odd.playable() == pytest.approx(even.playable(), abs=0.5)


class TestTakes:
    def test_takes_are_not_mapped(self):
        """A take recorded at this piano is already in its sensors' units."""
        loud = file_loudness(notes((60, 0, 1, 90), (62, 1, 2, 90)), 8, fit=False)
        assert loud(90) == 90

    def test_volume_still_moves_a_take(self):
        ev = notes((60, 0, 1, 90))
        assert file_loudness(ev, 1, fit=False)(90) == 0
        assert file_loudness(ev, 4, fit=False)(90) < file_loudness(ev, 8, fit=False)(90)


class TestLoad:
    def test_missing_file_means_defaults(self, tmp_path):
        cal = calibration.load(str(tmp_path / "nope.json"))
        assert cal.keys == {}

    def test_garbage_means_defaults(self, tmp_path):
        p = tmp_path / "calibration.json"
        p.write_text("{not json")
        assert calibration.load(str(p)).keys == {}

    def test_round_trip(self, tmp_path):
        p = tmp_path / "calibration.json"
        cal = Calibration({"60": {"mr": 0.2}}, info={"mic": "test"})
        p.write_text(json.dumps(cal.to_json()))
        back = calibration.load(str(p))
        assert back.mr(60) == 0.2 and back.info == {"mic": "test"}


def wait_for(cond, timeout=3.0):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if cond():
            return True
        time.sleep(0.005)
    return False


class TestPlayerWithCalibration:
    def test_plays_the_rendered_piece_after_a_lead_in(self):
        out = CollectOut()
        p = Player(out, calibration=Calibration())
        p.load(notes((60, 0.0, 0.03, 64), (64, 0.1, 0.4, 64)), 0.4)
        p.play()
        assert wait_for(lambda: not p.playing)
        # The 30 ms note is held for its minimum, released before the next is even sent.
        assert [s[:2] for s in out.sent] == [("on", 60), ("off", 60), ("on", 64), ("off", 64)]

    def test_volume_change_re_renders(self):
        out = CollectOut()
        p = Player(out, calibration=Calibration())
        p.load(notes((60, 0.0, 0.1, 40), (62, 0.1, 0.2, 80)), 0.2)
        p.set_volume(11)
        p.play()
        assert wait_for(lambda: not p.playing)
        loud = [s[2] for s in out.sent if s[0] == "on"]
        out2 = CollectOut()
        p2 = Player(out2, calibration=Calibration())
        p2.load(notes((60, 0.0, 0.1, 40), (62, 0.1, 0.2, 80)), 0.2)
        p2.play()
        assert wait_for(lambda: not p2.playing)
        assert all(a > b for a, b in zip(loud, [s[2] for s in out2.sent if s[0] == "on"]))


class TestLooperWithCalibration:
    def make(self):
        out = CollectOut()
        return Looper(out, clock=lambda: 0.0, calibration=Calibration()), out

    def test_a_note_at_the_loop_start_goes_out_at_once_on_the_first_pass(self):
        lp, out = self.make()
        lp.record(now=10.0)
        lp.note_in("on", 60, 64, now=10.0)
        lp.note_in("off", 60, now=10.5)
        lp.close_loop(now=12.0)
        assert ("on", 60, Calibration().velocity(60, 64)) in out.sent

    def test_and_at_the_end_of_the_pass_before_on_later_passes(self):
        lp, out = self.make()
        lp.record(now=10.0)
        lp.note_in("on", 60, 64, now=10.0)
        lp.note_in("off", 60, now=10.5)
        lp.close_loop(now=12.0)
        out.sent.clear()
        lp.poll(now=13.95)                                   # 0.05 before the second pass
        assert [s[:2] for s in out.sent] == [("off", 60), ("on", 60)]

    def test_saving_writes_what_was_played_not_what_was_sent(self):
        lp, _ = self.make()
        lp.record(now=10.0)
        lp.note_in("on", 60, 40, now=10.2)
        lp.note_in("off", 60, now=10.25)
        lp.finish_take(now=11.0)
        got = [(e.kind, round(e.time, 6), e.a, e.b) for e in lp.merged_events()]
        assert got == [("on", 0.2, 60, 40), ("off", 0.25, 60, 0)]


class TestAdjacentNotes:
    """Zeus no longer leaves a gap for the key to lift: a note may end at the very millisecond the
    next note of the same pitch begins. Lifting the key in time is this piano's business."""

    def test_the_first_is_let_go_in_time_for_the_second_and_both_are_on_time(self):
        cal = Calibration()
        ev = [Event("on", 1.0, 60, 64), Event("off", 1.5, 60), Event("on", 1.5, 60, 64), Event("off", 2.0, 60)]
        for order in (ev, [ev[0], ev[2], ev[1], ev[3]]):                     # whichever of the two comes first in the list
            r = [s for s in cal.render(order, AS_IS) if s.a == 60]
            assert [s.kind for s in r] == ["on", "off", "on", "off"]
            on1, off1, on2, off2 = r
            assert on2.time - off1.time >= cal.mr(60) - 1e-9                 # the key is back up before it goes again
            assert on2.time + cal.l_on(60, on2.b) == pytest.approx(1.5)      # and the second strikes when written
            assert off1.time >= on1.time + cal.l_on(60, on1.b) - 1e-9        # the first was not cut before it struck
            assert on2.sound == 1.5 and off2.sound == 2.0

    def test_a_run_of_repeated_notes_with_no_gaps_all_sound(self):
        cal = Calibration()
        ev = []
        for i in range(8):                                                   # eighths at 120: 250 ms each, back to back
            ev += [Event("on", 1.0 + i * 0.25, 60, 70), Event("off", 1.25 + i * 0.25, 60)]
        r = [s for s in cal.render(ev, AS_IS) if s.a == 60]
        assert [s.kind for s in r] == ["on", "off"] * 8
        ons, offs = r[0::2], r[1::2]
        for i in range(7):
            assert ons[i + 1].time - offs[i].time >= cal.mr(60) - 1e-9
            assert offs[i].time >= ons[i].time + cal.l_on(60, ons[i].b) - 1e-9


class TestFigures:
    """The pieces of one ornament carry a figure number (Event.fig). Opening a figure out evenly
    was tried on the piano against leaving the repeat to land late (2026-11-28, Gute Nacht bar 5,
    blind): Rich could not tell them apart, and the sensors showed why (gaps 78-82/111-121 ms
    against 55-56/115-120), so there is one way and the number is carried for when it is needed."""

    def test_a_figure_is_played_by_the_same_rules_as_any_notes(self):
        marked = [Event("on", 11.809, 64, 45, 1), Event("off", 11.879, 64, 0, 1), Event("on", 11.879, 65, 45, 1),
                  Event("off", 11.949, 65, 0, 1), Event("on", 11.949, 64, 45, 1), Event("off", 12.093, 64, 0, 1)]
        plain = [Event(e.kind, e.time, e.a, e.b) for e in marked]
        cal = Calibration()
        assert cal.render(marked, lambda v: 58.0) == cal.render(plain, lambda v: 58.0)

    def test_a_too_quick_ornament_loses_its_first_note(self):
        """Zeus's inverted mordent in the Chopin nocturne, bar 6: F, G, F in 46 ms notes, the F again
        after 92 ms where the key needs about 180. The first F is not sent; G and F are played where
        they were written, which is 30-40 ms after the left hand. Moving them up to the beat was also
        tried blind at the piano (2026-11-28): Rich could not tell the two apart, so there is one way."""
        ev = [Event("on", 22.280, 77, 43, 1), Event("off", 22.326, 77, 0, 1), Event("on", 22.326, 79, 43, 1),
              Event("off", 22.372, 79, 0, 1), Event("on", 22.372, 77, 43, 1), Event("off", 22.465, 77, 0, 1)]
        cal = Calibration()
        r = cal.render(ev, lambda v: 58.0)
        assert [(s.a, round(s.time + cal.l_on(s.a, s.b), 3)) for s in r if s.kind == "on"] == [(79, 22.326), (77, 22.372)]


# --- a change of pedal is given time to damp (measured and heard on the grand, 2026-11-29) --------

def _sustain(sent):
    return [(round(s.sound, 3), s.b) for s in sent if s.kind == "cc" and s.a == 64]


def test_a_quick_change_of_pedal_stays_up_long_enough_to_damp():
    """Zeus changes the pedal with each new bass note: up as it is struck, down 90 ms later. On
    this piano that left the dampers no time to fall and every harmony ran into the next."""
    from pianod.calibration import PEDAL_UP_MIN, PEDAL_CATCH, lifted
    ev = [Event("cc", 0.0, 64, 127), Event("on", 0.0, 36, 60), Event("off", 1.9, 36),
          Event("cc", 2.0, 64, 0), Event("on", 2.0, 41, 60), Event("cc", 2.09, 64, 127),
          Event("on", 2.1, 65, 60), Event("off", 2.2, 65),          # let go while the pedal is still coming
          Event("off", 2.05, 41 + 12), Event("off", 3.5, 41),
          Event("cc", 4.0, 64, 0)]
    out = lifted(ev)
    downs = [e.time for e in out if e.kind == "cc" and e.b >= 64]
    assert downs == [0.0, 2.0 + PEDAL_UP_MIN]                        # the up is when the music says; the down waits
    assert [e.time for e in out if e.kind == "cc" and e.b < 64] == [2.0, 4.0]
    offs = {e.a: e.time for e in out if e.kind == "off"}
    assert offs[65] == 2.0 + PEDAL_UP_MIN + PEDAL_CATCH              # held until the pedal has it
    assert offs[36] == 1.9 and offs[41] == 3.5                       # the others as written
    assert offs[53] == 2.05                                          # let go before the music's pedal: not the pedal's to keep
    assert [e for e in out if e.kind == "on"] == [e for e in ev if e.kind == "on"]


def test_a_change_that_already_leaves_time_is_not_touched_and_a_brief_pedal_is_left_out():
    from pianod.calibration import lifted
    slow = [Event("cc", 0.0, 64, 127), Event("cc", 1.0, 64, 0), Event("cc", 1.4, 64, 127), Event("cc", 3.0, 64, 0)]
    assert lifted(slow) is slow
    # down 90 ms after an up, and up again 150 ms after that: put down late it would be down for no time
    brief = [Event("cc", 0.0, 64, 127), Event("cc", 1.0, 64, 0), Event("cc", 1.09, 64, 127), Event("cc", 1.24, 64, 0),
             Event("on", 1.3, 60, 60), Event("off", 1.6, 60)]
    assert [(e.time, e.b) for e in lifted(brief) if e.kind == "cc"] == [(0.0, 127), (1.0, 0)]


def test_the_rendered_pedal_carries_the_change_and_its_measured_times():
    cal = Calibration()
    ev = [Event("cc", 0.0, 64, 127), Event("cc", 2.0, 64, 0), Event("cc", 2.09, 64, 127), Event("cc", 4.0, 64, 0),
          Event("on", 2.0, 48, 60), Event("off", 3.0, 48)]
    sent = [s for s in cal.render(ev, lambda v: 60) if s.kind == "cc"]
    assert [(round(s.sound, 3), s.b) for s in sent] == [(0.0, 127), (2.0, 0), (2.25, 127), (4.0, 0)]
    # sent early by what the pedal takes: 65 ms to go down, 85 ms to come up (measured on its own sensor)
    assert [round(s.sound - s.time, 3) for s in sent] == [0.065, 0.085, 0.065, 0.085]
