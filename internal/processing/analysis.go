package processing

// EveryAnalysisSteps are those of AnalyzerSteps every movie and episode runs:
// all but chromaprint, which only an episode with others in its season does.
var EveryAnalysisSteps = []string{"tidb", "chapter", "blackframe", "silence", "subtitle"}

// NewFileNote is what the details of an analysis step say while the step reads
// the file a title was given in place of another: such a step is retried when
// the analyzer gives up on the title, never skipped. A worker's report of the
// step writes its own details over it.
const NewFileNote = "new file"

// NewMatchNote is what the details of the tidb step say while a title's marks
// wait to be looked up again, by the match it got in place of another. The
// retries send such a step at their next sweep (retry.Sweep).
const NewMatchNote = "new match"

// NoFileNote is what the details of the tidb step say of a title that got
// another match and whose marks nothing can look up by it.
const NoFileNote = "new match, and no original to analyse: its marks are not looked up again"
