/* STEP is triangulated in a disposable worker. This worker has no machine API. */
importScripts('/assets/vendor/occt-import-js.js');
self.onmessage=async ({data})=>{
  try{
    const occt=await occtimportjs({locateFile:name=>'/assets/vendor/'+name});
    const result=occt.ReadStepFile(new Uint8Array(data.buffer),{linearUnit:'millimeter',linearDeflectionType:'absolute_value',linearDeflection:0.15,angularDeflection:0.35});
    if(!result.success)throw new Error('STEP conversion failed. The original remains in the local cache.');
    self.postMessage({units:'mm',converter:'occt-import-js 0.0.23; 0.15 mm tessellation',meshes:result.meshes.map(m=>({name:m.name||'STEP component',positions:Array.from(m.attributes.position.array),indices:Array.from(m.index.array),...(m.color?{color:m.color}:{})}))});
  }catch(e){self.postMessage({error:e.message||String(e)})}
};
