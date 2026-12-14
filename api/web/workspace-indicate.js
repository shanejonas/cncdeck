import { sentenceCase } from './machining.js';

const distance = x => x.toFixed(3);
const xyz = p => p.map(distance).join(', ');
const esc = text => String(text).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));

export function liveIndication(vise, latest, released, supportHeight, machineYaw, above=null, preparation='', machining=false) {
  const record = latest?.record;
  const line = record?.result?.fit;
  let result = '';
  if (record) {
    const label = latest.matches_fixed_setup ? 'Measured fixed jaw' : record.state === 'completed' ? 'Previous fixed-jaw measurement' : 'Last sweep · ' + record.state;
    result = '<h3>'+esc(label)+'</h3>';
    if (line) result += `<p>Alignment ${distance(line.alignment_degrees)}° · ${distance(line.error_across_span_mm)} mm across ${record.result.plan.span_mm} mm. Fit RMS ${distance(line.rms_mm)} mm.</p><p>Estimated face midpoint in machine XY: ${xyz(line.estimated_face_midpoint_machine_xy_mm)} mm, using the configured ball diameter. Plate origin and support Z still need separate datums.</p>`;
    if (record.error) result += '<p class="ws-problem">'+esc(sentenceCase(record.error))+'</p>';
  }
  const quarter=((Math.round((vise.jaws.fixed.pose.yaw_degrees+machineYaw)/90)%4)+4)%4;
  const firstSide=['−X','−Y','+X','+Y'][quarter], approach=['+Y','−X','−Y','+X'][quarter];
  const height=vise.jaws.reference.contact_height_mm-supportHeight;
  const staging=`<p>Start ${distance(vise.jaws.reference.sample_span_mm/2)} mm toward ${firstSide} from the fixed face midpoint. Set the ball center ${distance(height)} mm above the built-in parallel, with a 1 mm gap from the ball to the smooth face. Confirm ${approach} points into that face on the machine.</p>`;
  if(released) return result + staging + '<p>CNCdeck released the connection. Use the Makera controller to jog to the first station, then disconnect it.</p><button id="ws-reconnect-jog">Reconnect CNCdeck</button>';
  if(preparation)return result+preparation;
  const measured=latest?.matches_fixed_setup;
  if(machining){
    if(measured)return `<h3>Fixed jaw measured</h3><p>${distance(line.alignment_degrees)}° · ${distance(line.error_across_span_mm)} mm across ${record.result.plan.span_mm} mm</p><button class="quiet" id="${above?'ws-review-find':'ws-review-overhead'}">Measure again</button>`;
    return result+`<button id="${above?'ws-review-find':'ws-review-overhead'}">${above?'Begin jaw probe':'Begin approach'}</button>`;
  }

  const overheadReview=`<button id="ws-review-overhead" ${!measured && above===false?'':'class="secondary"'}>Begin overhead approach</button>`;
  const faceReview=`<button id="ws-review-find" ${!measured && above?'':'class="secondary"'}>Begin jaw probe</button>`;
  let note='First position the probe above the fixed insert. The overhead move stops there for a visual check.';
  if(measured)note='Stock planning uses the nominal face. To measure again, use the controls below.';
  else if(above)note='The mill reports the overhead XYZ for this insert. Begin the jaw probe when ready.';
  return `${result}<p>Fixed jaw · ${vise.jaws.fixed.bolt_holes.map(esc).join(' / ')}</p><p>${note}</p><div class="actions">${above?faceReview+overheadReview:overheadReview+faceReview}</div><details><summary>Manually staged sweep</summary>${staging}<button class="quiet" id="ws-review-sweep">Begin from current position</button><button class="quiet" id="ws-release-jog">Release for Makera jogging</button></details>`;
}

export function jawReviewContents(plan) {
  let path, confirmation, command;
  if (plan.mode==='find') {
    path=`<ol><li>Touch the insert top, searching down up to ${distance(plan.approach.top_search_mm)} mm.</li><li>Find the face in ${esc(plan.search_direction)}, then measure five points along ${esc(plan.traverse_direction)} over ${distance(plan.span_mm)} mm.</li><li>Return to clearance Z and report the alignment error.</li></ol>`;
    confirmation='The ball is over the solid middle of the fixed insert. The sweep clears the adjustable jaw, fasteners, and probe holder, and the machine is safe for motion.';
    command='Begin jaw probe';
  } else if (plan.mode==='overhead') {
    const a=plan.approach;
    path=`<p>Move from machine XYZ <strong>${xyz(a.start_machine_mm)}</strong> to <strong>${xyz(a.overhead_machine_mm)}</strong> mm. Z stays at clearance.</p><small>${esc(a.xy_basis)}</small>`;
    confirmation='The saved holes match the fixed jaw. The probe and holder clear the overhead path, and the machine is safe for motion.';
    command='Begin approach';
  } else {
    const points=plan.machine_starts_mm||[];
    path=points.length?`<p>First machine XYZ ${xyz(points[0])} mm. Search ${esc(plan.search_direction)} up to 2 mm at 30 mm/min. Retract after each contact, then step ${esc(plan.traverse_direction)} ${distance(plan.span_mm/4)} mm. Z stays fixed.</p><details><summary>Five start positions</summary><ol>${points.map(p=>'<li>'+xyz(p)+' mm</li>').join('')}</ol></details>`:'';
    confirmation='The holes and directions match the setup. The ball is about 1 mm clear of the smooth face at contact height, the sweep clears both jaws and hardware, and the machine is safe for motion.';
    command='Begin jaw probe';
  }
  if(plan.problems.length)return path+plan.problems.map(s=>'<p class="ws-problem">'+esc(sentenceCase(s))+'</p>').join('');
  if(plan.mode==='overhead' && plan.approach.at_overhead)return path+'<p>Already at the overhead position. Proceed directly to Begin jaw probe.</p>';
  if(!plan.id)throw new Error('CNCdeck could not issue a motion review.');
  return path+`<label class="ws-clearance-confirm"><input type="checkbox" id="ws-confirm-sweep"> <span>${confirmation}</span></label><button id="ws-run-sweep" disabled>${command}</button>`;
}
