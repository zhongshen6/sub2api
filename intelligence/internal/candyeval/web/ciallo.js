"use strict";

// Reuse the common text-probe table, selection and detail interactions.
const cialloProbe = createTextProbe("ciallo", "ciallos", ["命中", "未命中", "命中率"]);
const {expanded: cialloExpanded, answersExpanded: cialloAnswersExpanded, selected: cialloSelected, run: runCiallo, tip: cialloTip, render: renderCiallo, initialize: initializeCiallo, renderRow: renderCialloRow, scopeMatch: cialloScopeMatch} = cialloProbe;
