import {useState} from 'react';
import {diagnostic} from './i18n.js';

// Keep the message source so changing language also updates feedback already on screen.
export default function useFeedback() {
  const [source, setSource] = useState('');
  const text = typeof source === 'function' ? source() : diagnostic(source);
  return [text, next => setSource(() => next)];
}
