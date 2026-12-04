import React from 'react';
import {languages, msg} from './i18n.js';

export default function LanguagePicker({language, onChange}) {
  return <select className="language-picker" aria-label={msg('界面语言')}
    value={language} onChange={event => onChange(event.target.value)}>
    {Object.entries(languages).map(([code, name]) =>
      <option key={code} lang={code} value={code}>{name}</option>)}
  </select>;
}
