"use strict";

// Audio grading is server-side; the UI consumes the same result contract.
const audioProbe = createTextProbe("audio", "audios", ["通过", "未识别", "通过率"], true);
const {expanded: audioExpanded, answersExpanded: audioAnswersExpanded, selected: audioSelected, run: runAudio, tip: audioTip, render: renderAudio, initialize: initializeAudio} = audioProbe;
